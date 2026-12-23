package orch

import (
	"errors"
	"strings"
	"testing"
)

func TestPushError(t *testing.T) {
	clash := "To https://github.com/o/r.git\n!\trefs/heads/brine/x:refs/heads/brine/x\t[remote rejected] (cannot lock ref 'refs/heads/brine/x': 'refs/heads/brine' exists; cannot create 'refs/heads/brine/x')\nDone"
	for _, c := range []struct{ out, want string }{
		{clash, `already has a branch named "brine", so brine/x cannot sit next to it. Publish to another name, for example brine-x`},
		{"! [rejected] main -> main (non-fast-forward)", "Brine never force-pushes"},
		{"fatal: could not read Username", "push failed: fatal: could not read Username"},
	} {
		if err := pushError(c.out, "brine/x"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("pushError(%q) = %v, want it to contain %q", c.out, err, c.want)
		}
	}
}

func TestScanResult(t *testing.T) {
	rest, err := scanResult("brine-scan: ok 31 commits\n=\trefs/heads/x:refs/heads/x\t[up to date]\nDone")
	if err != nil || strings.Contains(rest, "brine-scan") || !strings.Contains(rest, "Done") {
		t.Fatalf("clean: %q %v", rest, err)
	}
	if got := scanOK("brine-scan: ok 31 commits\nDone"); got != "Secret scan (gitleaks): 31 commits, no leaks found." {
		t.Fatalf("summary: %q", got)
	}
	_, err = scanResult("brine-scan: leaks 1 in 3 commits\nbrine-leak: generic-api-key config/app.env:4 1a2b3c4d")
	if !errors.Is(err, ErrSecrets) || !strings.Contains(err.Error(), "generic-api-key config/app.env:4 1a2b3c4d") {
		t.Fatalf("leaks: %v", err)
	}
	for _, out := range []string{"brine-scan: unavailable", "brine-scan: failed\nboom"} {
		if _, err := scanResult(out); err == nil || !strings.Contains(err.Error(), "Nothing was pushed") && !strings.Contains(err.Error(), "nothing was pushed") {
			t.Fatalf("%q: %v", out, err)
		}
	}
}

// GitHub refusing workflow files is said plainly, with the fix: reconnect
// GitHub, never move the workflows away.
func TestPushErrorWorkflowScope(t *testing.T) {
	out := "! [remote rejected] brine/x -> brine/x (refusing to allow an OAuth App to create or update workflow `.github/workflows/ci.yml` without `workflow` scope)"
	err := pushError(out, "brine/x")
	if !errors.Is(err, ErrWorkflowScope) || !strings.Contains(err.Error(), "Settings → Accounts") || !strings.Contains(err.Error(), "Do not move") {
		t.Fatalf("workflow scope: %v", err)
	}
}
