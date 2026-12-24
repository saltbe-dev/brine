package api

import (
	"context"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

// The session image can be missing (built nowhere, not pulled yet, a private
// package). The runtimes then fail each action with their own raw text; these
// helpers let the status say it once, and turn those raw errors into one
// message the screens can translate.

// imageCode is the "code" of an error answer caused by a missing image.
const imageCode = "image_missing"

// sessionImage is the image this daemon runs sessions from, for error answers.
var sessionImage atomic.Value // string

var missingImageRe = regexp.MustCompile(`(?i)no such image|unable to find image|image not known|pull access denied|manifest unknown|repository does not exist|requested access to the resource is denied`)

// isMissingImage reports whether msg is a runtime's complaint about an image
// that is not here and could not be pulled.
func isMissingImage(msg string) bool { return missingImageRe.MatchString(msg) }

type imageProbe struct {
	mu    sync.Mutex
	at    time.Time
	ready bool
}

const imageProbeTTL = 10 * time.Second

// imageReady reports whether the session image exists locally. The answer is
// kept for a few seconds: screens ask often and the check runs the runtime.
func (s *Server) imageReady(ctx context.Context) bool {
	if s.M == nil || s.Image == "" {
		return true
	}
	p := &s.probe
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.at.IsZero() && time.Since(p.at) < imageProbeTTL {
		return p.ready
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ok, err := s.M.Backend().ImagePresent(cctx, s.Image)
	if err != nil {
		// The runtime did not answer: say nothing rather than a wrong thing.
		return true
	}
	p.at, p.ready = time.Now(), ok
	return ok
}

// imageStatus is what settings report about the session image.
func (s *Server) imageStatus(ctx context.Context) map[string]any {
	return map[string]any{"name": s.Image, "ready": s.imageReady(ctx)}
}
