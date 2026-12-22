package projfiles

import (
	"context"

	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/store"
)

// OrchPusher publishes through orch.Publisher: a short-lived container that
// reads the working copy read-only, runs the secret scan (gitleaks) and
// pushes with the project's GitHub sign-in, never forcing.
type OrchPusher struct{ P *orch.Publisher }

func (o OrchPusher) Push(ctx context.Context, x store.Session, to string) (string, error) {
	plan, err := o.P.Plan(ctx, x, to)
	if err != nil {
		return "", err
	}
	return o.P.Push(ctx, x, plan)
}

func (o OrchPusher) OpenPR(ctx context.Context, x store.Session, to, title, body string) (string, error) {
	plan, err := o.P.Plan(ctx, x, to)
	if err != nil {
		return "", err
	}
	return o.P.OpenPR(ctx, x, plan, orch.PROptions{Title: title, Body: body})
}
