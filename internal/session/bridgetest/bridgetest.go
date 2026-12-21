// Package bridgetest runs a session's bridge scripts (internal/session,
// bridge.go) on a folder of this computer, standing in for the session's
// container. For tests only: Brine itself never runs them outside a
// container.
package bridgetest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/session"
)

// Ran counts the scripts run.
type Ran struct {
	mu sync.Mutex
	N  int
}

// Count is how many ran.
func (r *Ran) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.N
}

// Local is dir as a session's clone.
func Local(t testing.TB, dir string, ran *Ran) session.Workspace {
	return session.Workspace{Dir: dir, Exec: func(ctx context.Context, argv []string, o env.ExecOpts) (execx.Result, error) {
		if ran != nil {
			ran.mu.Lock()
			ran.N++
			ran.mu.Unlock()
		}
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		var out, errb bytes.Buffer
		c.Stdin, c.Stdout, c.Stderr = o.Stdin, &out, &errb
		err := c.Run()
		r := execx.Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			r.Code, err = ee.ExitCode(), nil
		}
		max := o.MaxBytes
		if max == 0 {
			max = 1 << 20
		}
		if len(r.Stdout) > max {
			r.Stdout, r.Truncated = r.Stdout[:max], true
		}
		return r, err
	}}
}
