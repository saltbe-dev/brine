package accounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/store"
)

// signInGitHub runs one sign-in to its end, as gh would leave it.
func signInGitHub(t *testing.T, m *Manager, id string) Info {
	t.Helper()
	s, err := m.LoginSpec(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Mounts) != 1 || s.Mounts[0].Source != m.Dir(id) || !strings.HasSuffix(s.Mounts[0].Target, "/.config/gh") {
		t.Fatalf("%s mounts: %+v", id, s.Mounts)
	}
	if err := os.WriteFile(filepath.Join(m.Dir(id), "hosts.yml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m.LoginDone(context.Background(), id)
}

func TestSeveralGitHubAccounts(t *testing.T) {
	ctx := context.Background()
	m, st, dir := newManager(t)
	for _, p := range []string{"p-home", "p-work"} {
		if err := st.AddProject(ctx, store.Project{ID: p, Name: p, HostPath: filepath.Join(dir, p)}); err != nil {
			t.Fatal(err)
		}
	}
	use := func(project, account string) string {
		t.Helper()
		d, err := m.GitHubDir(ctx, project, account)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Base(d)
	}
	if _, err := m.GitHubDir(ctx, "p-home", ""); !errors.Is(err, ErrGitHubOff) {
		t.Fatalf("signed out: %v", err)
	}

	signInGitHub(t, m, GitHubID)
	work := NewGitHubID()
	if !IsGitHub(work) || IsGitHub("github-") || IsGitHub("github-../../x") {
		t.Fatalf("ids: %q", work)
	}
	if err := m.SetGitHubDefault(ctx, work); !errors.Is(err, ErrNotFound) {
		t.Fatalf("default before its sign-in: %v", err)
	}
	if in := signInGitHub(t, m, work); !in.Connected || in.ID != work {
		t.Fatalf("second account: %+v", in)
	}
	if err := m.SetGitHubLogin(ctx, work, "octo-work"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetGitHubLogin(ctx, work, "a b\n"); !errors.Is(err, ErrInput) {
		t.Fatalf("bad login: %v", err)
	}
	in := get(t, m, GitHubID)
	if len(in.GitHub) != 2 || in.GitHub[0].ID != GitHubID || !in.GitHub[0].Default || in.GitHub[1].Login != "octo-work" || in.GitHub[1].Default {
		t.Fatalf("accounts: %+v", in.GitHub)
	}
	if len(m.List(ctx)) != len(providers) {
		t.Fatal("the extra account is a card of its own")
	}

	// The default, until a project chooses.
	if use("p-home", "") != GitHubID || use("p-work", "") != GitHubID || use("", work) != work {
		t.Fatal("wrong account")
	}
	if err := m.SetGitHubProject(ctx, "p-work", work); err != nil {
		t.Fatal(err)
	}
	if use("p-work", "") != work || use("p-home", "") != GitHubID {
		t.Fatal("the project's choice")
	}
	if ps := get(t, m, GitHubID).Projects; len(ps) != 1 || ps["p-work"] != work {
		t.Fatalf("projects: %v", ps)
	}
	if err := m.SetGitHubDefault(ctx, work); err != nil {
		t.Fatal(err)
	}
	if use("p-home", "") != work {
		t.Fatal("the new default")
	}

	// Disconnected: its project gets an error, not another account's name.
	if err := m.Remove(ctx, work); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Dir(work)); !os.IsNotExist(err) {
		t.Fatal("its folder was kept")
	}
	if _, err := m.GitHubDir(ctx, "p-work", ""); !errors.Is(err, ErrGitHubOff) || !strings.Contains(err.Error(), "was disconnected") {
		t.Fatalf("after disconnecting: %v", err)
	}
	if use("p-home", "") != GitHubID {
		t.Fatal("no default left")
	}
	if err := m.SetGitHubProject(ctx, "p-work", ""); err != nil || use("p-work", "") != GitHubID {
		t.Fatalf("back to the default: %v", err)
	}

	// The card stays connected while any account is.
	other := NewGitHubID()
	signInGitHub(t, m, other)
	if err := m.Remove(ctx, GitHubID); err != nil {
		t.Fatal(err)
	}
	if !m.Connected(ctx, GitHubID) || use("p-home", "") != other {
		t.Fatal("the account left is not used")
	}

	// A sign-in that was given up leaves nothing.
	gone := NewGitHubID()
	if _, err := m.LoginSpec(gone); err != nil {
		t.Fatal(err)
	}
	if in := m.LoginDone(ctx, gone); in.Connected {
		t.Fatal("connected without a sign-in")
	}
	if _, err := os.Stat(m.Dir(gone)); !os.IsNotExist(err) {
		t.Fatal("its folder was kept")
	}
	// Never an account of a session's CLI.
	if len(m.Mounts(other)) != 0 {
		t.Fatal("a session gets a GitHub sign-in")
	}
	if l, _ := m.Launch(ctx, other); l.AuthMode != "none" || len(l.Secrets) != 0 {
		t.Fatalf("launch: %+v", l)
	}
}

// Brine's GitHub sign-in asks for the workflow permission, or GitHub
// refuses every push that touches .github/workflows.
func TestGitHubSignInAsksForWorkflows(t *testing.T) {
	p, ok := find(GitHubID)
	if !ok {
		t.Fatal("no GitHub provider")
	}
	cmd := strings.Join(p.loginCmd, " ")
	if !strings.Contains(cmd, "--scopes workflow") {
		t.Fatalf("login: %s", cmd)
	}
}
