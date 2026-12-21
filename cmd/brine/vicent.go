package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/vicent"
)

// bridgeSessions is what the Vicent bridge needs of sessions.
type bridgeSessions struct{ m *session.Manager }

func (b bridgeSessions) Get(ctx context.Context, id string) (store.Session, error) {
	return b.m.Get(ctx, id)
}
func (b bridgeSessions) Workspace(ctx context.Context, id string) (session.Workspace, error) {
	return b.m.Workspace(ctx, id)
}
func (b bridgeSessions) Working(id string) bool {
	st, _ := b.m.Attention(id)
	return st == session.AttentionWorking
}
func (b bridgeSessions) Tell(ctx context.Context, id, text string) error {
	return b.m.SendInput(ctx, id, text, nil, true)
}
func (b bridgeSessions) Wake(ctx context.Context, id string) error {
	x, err := b.m.Get(ctx, id)
	if err != nil {
		return err
	}
	switch x.Status {
	case store.StatusPaused:
		_, err = b.m.Do(ctx, id, session.Resume)
	case store.StatusStopped:
		_, err = b.m.Do(ctx, id, session.Start)
	}
	return err
}

// bridgeHooks reach a session's ports through the preview's own path.
func bridgeHooks(pv *preview.Service) (vicent.TunnelHooks, func(ctx context.Context, x store.Session, port int) string) {
	ports := func(ctx context.Context, x store.Session) ([]int, error) {
		ls, err := pv.ListPorts(ctx, x)
		out := make([]int, 0, len(ls))
		for _, l := range ls {
			out = append(out, l.Port)
		}
		return out, err
	}
	dir := func(ctx context.Context, x store.Session, port int) string {
		ls, _ := pv.ListPorts(ctx, x)
		for _, l := range ls {
			if l.Port == port && l.Dir != "." {
				return l.Dir
			}
		}
		return ""
	}
	return vicent.TunnelHooks{Ports: ports, Dial: pv.DialSession}, dir
}

// vicentApp is Vicent's side of the preview proxy (internal/preview, app.go):
// its two ports, the headers of the embedding contract and its manager's
// hooks. spec is the first of the two ports, or "off".
func vicentApp(spec string, vm *vicent.Manager) (*preview.App, error) {
	if spec == "off" || spec == "" || vm == nil {
		return nil, nil
	}
	first, err := strconv.Atoi(spec)
	if err != nil || first < 1024 || first > 65000 {
		return nil, fmt.Errorf("--vicent-ports: want the first of two ports (1024 to 65000) or off, got %q", spec)
	}
	return &preview.App{
		ID: vicent.AppID, UIPort: first, FramesPort: first + 1, UICPort: vicent.UIPort, FramesCPort: vicent.FramesPort,
		Container: vm.Container,
		Wake: func(ctx context.Context) error {
			if err := vm.Wake(ctx); errors.Is(err, vicent.ErrNotReady) {
				return &preview.Error{State: preview.StateRestarting}
			} else if err != nil {
				return err
			}
			return nil
		},
		Secret:       vm.Secret,
		Track:        vm.Track,
		HeaderPrefix: "X-Vicent-",
		Headers: preview.AppHeaders{Secret: "X-Vicent-Embed", ParentOrigin: "X-Vicent-Parent-Origin",
			UIOrigin: "X-Vicent-UI-Origin", PreviewOrigin: "X-Vicent-Preview-Origin"},
		// Its interface, a stream, a socket, video: more than a dev server.
		MaxConns: 24,
		// The bridge (internal/vicent, bridge.go): Brine's server only.
		Private: "/api/brine",
	}, nil
}
