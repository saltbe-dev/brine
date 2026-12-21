package vicent

import (
	"bytes"
	"context"
	"errors"
	"time"
)

// Pictures of the screens after the copy opened (contract: GET
// /api/brine/projects/{id} frames say "still"; PUT …/frames/{fid}/still,
// image/png, 204). While a project is linked, Brine fills in the frames
// that have none: each path once per link, never again after a failure,
// and not at all for an older Vicent (404).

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
}

// stillEvery is how often a linked project's frames are looked at.
var stillEvery = 30 * time.Second

// fillStills gives pictures to the frames of l's project that have none,
// in the background; pre, when not nil, brings those taken for the opening
// (they are used rather than taken again).
func (b *Bridge) fillStills(l Link, pre <-chan []shot) {
	b.stillMu.Lock()
	if b.stills == nil {
		b.stills = map[string]*stillState{}
	}
	st := b.stills[l.ID]
	if st == nil {
		st = &stillState{tried: map[string]bool{}}
		b.stills[l.ID] = st
	}
	if st.busy || st.old || (pre == nil && time.Since(st.last) < stillEvery) {
		b.stillMu.Unlock()
		return
	}
	st.busy, st.last = true, time.Now()
	b.stillMu.Unlock()
	go func() {
		defer func() {
			b.stillMu.Lock()
			st.busy = false
			b.stillMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		ready := map[string][]byte{}
		if pre != nil {
			select {
			case shots := <-pre:
				for _, s := range shots {
					if !s.phone {
						ready[s.path] = s.png
					}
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
			if f.Still || !projectIDRe.MatchString(f.ID) {
				continue
			}
			b.stillMu.Lock()
			done := st.tried[f.Path]
			b.stillMu.Unlock()
			png := ready[f.Path]
			if done || (png == nil && !up) {
				continue // tried already, or no server to take it from now
			}
			b.stillMu.Lock()
			st.tried[f.Path] = true
			b.stillMu.Unlock()
			if png == nil {
				if png, err = ws.Still(ctx, l.DevPort, f.Path, 1280, 800, b.cookies(l.Session, l.DevPort)); err != nil {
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
	}()
}
