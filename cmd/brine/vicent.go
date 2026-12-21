package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/vicent"
)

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
	}, nil
}
