package vicent

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/LucasUltremare/brine/internal/session"
)

// Pictures of the screens after the copy opened (contract: GET
// /api/brine/projects/{id} frames say "still"; PUT …/frames/{fid}/still,
// image/png, 204). Each open sends every frame a fresh picture once; while
// a project is linked, Brine fills in the frames that have none, each path
// once, never again after a failure, and not for an older Vicent (404).

var errOldStills = errors.New("this Vicent takes no pictures")

// putStill is PUT /api/brine/projects/{id}/frames/{fid}/still.
func (c *client) putStill(ctx context.Context, project, frame string, png []byte) error {
	resp, body, err := c.do(ctx, "PUT", "/api/brine/projects/"+project+"/frames/"+frame+"/still", bytes.NewReader(png), "image/png", jsonMax)
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == 404 || resp.StatusCode == 405:
		return errOldStills
	case resp.StatusCode/100 != 2:
		return &apiError{Code: resp.StatusCode, Body: body}
	}
	return nil
}

// dropStill is DELETE /api/brine/projects/{id}/frames/{fid}/still: the
// frame's old picture goes, as its page is broken now (204, also when it
// had none; an older Vicent's 404 or 405 is left alone).
func (c *client) dropStill(ctx context.Context, project, frame string) {
	_, _ = c.call(ctx, "DELETE", "/api/brine/projects/"+project+"/frames/"+frame+"/still", nil, nil, 200, 204, 404, 405)
}

// frameSize is the size a frame's picture is taken at: the frame's own
// (narrower than 600: as a phone), else 1280×800.
func frameSize(f FrameState) (int, int) {
	if f.Width < 200 || f.Height < 200 || f.Width > 3840 || f.Height > 3840 {
		return 1280, 800
	}
	return f.Width, f.Height
}

// cookies are the person's own for the session's port, from their preview
// (Bridge.Cookies), for pages behind a sign-in.
func (b *Bridge) cookies(session string, port int) string {
	if b.Cookies == nil {
		return ""
	}
	return b.Cookies(session, port)
}

type stillState struct {
	busy  bool
	old   bool            // an older Vicent: no more tries for this link
	tried map[string]bool // paths
	last  time.Time
	again *stillOpen // an open came while busy: its turn next
}

// stillOpen is an opening's pictures: pre brings those taken for it (nil
// when they went in the copy's zip), sent the paths that were in the zip.
type stillOpen struct {
	pre  <-chan []shot
	sent map[string]bool
}

// stillEvery is how often a linked project's frames are looked at.
var stillEvery = 30 * time.Second

// fillStills gives pictures to the frames of l's project, in the
// background. After an open (o not nil) every frame gets a fresh one once,
// over an old still too, the opening's own first; otherwise only the
// frames that have none, each path once. A broken page gets none.
func (b *Bridge) fillStills(l Link, o *stillOpen) {
	b.stillMu.Lock()
	if b.stills == nil {
		b.stills = map[string]*stillState{}
	}
	st := b.stills[l.ID]
	if st == nil {
		st = &stillState{tried: map[string]bool{}}
		b.stills[l.ID] = st
	}
	if st.busy {
		if o != nil {
			st.again = o
		}
		b.stillMu.Unlock()
		return
	}
	if st.old || (o == nil && time.Since(st.last) < stillEvery) {
		b.stillMu.Unlock()
		return
	}
	if o != nil {
		st.tried = map[string]bool{}
	}
	st.busy, st.last = true, time.Now()
	b.stillMu.Unlock()
	go func() {
		for {
			b.stillPass(l, st, o)
			b.stillMu.Lock()
			o, st.again = st.again, nil
			if o == nil || st.old {
				st.busy, st.again = false, nil
				b.stillMu.Unlock()
				return
			}
			st.tried, st.last = map[string]bool{}, time.Now()
			b.stillMu.Unlock()
		}
	}()
}

func (b *Bridge) stillPass(l Link, st *stillState, o *stillOpen) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ready := map[string][]byte{} // path, or path+" phone"
	if o != nil && o.pre != nil {
		select {
		case shots := <-o.pre:
			for _, s := range shots {
				k := s.path
				if s.phone {
					k += " phone"
				}
				ready[k] = s.png
			}
		case <-ctx.Done():
			return
		}
	}
	if b.M.getState() != StateReady {
		return
	}
	c := b.client()
	p, err := c.project(ctx, l.Project)
	if err != nil {
		return
	}
	var up bool
	var ws interface {
		Still(context.Context, int, string, int, int, string) ([]byte, error)
	}
	if w, err := b.Sessions.Workspace(ctx, l.Session); err == nil {
		ws, up = w, b.ServerUp(ctx, l)
	}
	for _, f := range p.Frames {
		if (o == nil && f.Still) || !projectIDRe.MatchString(f.ID) {
			continue
		}
		b.stillMu.Lock()
		done := st.tried[f.Path]
		b.stillMu.Unlock()
		w, h := frameSize(f)
		png := ready[f.Path]
		if w == 390 && h == 844 {
			png = ready[f.Path+" phone"]
		} else if w != 1280 || h != 800 {
			png = nil // the opening's are of another size
		}
		if done || (png == nil && !up) {
			continue // tried already, or no server to take it from now
		}
		b.stillMu.Lock()
		st.tried[f.Path] = true
		b.stillMu.Unlock()
		if o != nil && o.sent[f.Path] {
			continue // fresh in the copy's zip
		}
		if png == nil {
			// A broken page (an error overlay, a 5xx) gets none, and after an
			// open its old one goes; any other failure leaves it.
			if png, err = ws.Still(ctx, l.DevPort, f.Path, w, h, b.cookies(l.Session, l.DevPort)); err != nil {
				if o != nil && f.Still && errors.Is(err, session.ErrBrokenPage) {
					c.dropStill(ctx, l.Project, f.ID)
				}
				continue
			}
		}
		if err := c.putStill(ctx, l.Project, f.ID, png); errors.Is(err, errOldStills) {
			b.stillMu.Lock()
			st.old = true
			b.stillMu.Unlock()
			return
		}
	}
}
