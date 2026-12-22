package saltbe

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// The chip scope is asked for only when the person turned Chip on, and the
// products come from userinfo only with it.
func TestChipScopeOnlyWhenWanted(t *testing.T) {
	f := newFakeAuth(t)
	f.set(func(f *fakeAuth) { f.products = []string{"chip", "something-new"} })
	m := newMem()
	a := f.account(m)
	want := false
	a.WantChip = func(context.Context) bool { return want }

	link, err := a.Begin(ctx, back, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q := query(t, link); q.Get("scope") != scope {
		t.Fatalf("chip off asked for %q", q.Get("scope"))
	}
	browser(t, f, link)
	p, _ := a.Profile(ctx)
	if p.HasScope(ScopeChip) || len(p.Products) != 0 || p.HasChip() {
		t.Fatalf("without the chip scope: %+v", p)
	}

	want = true
	link, err = a.Begin(ctx, back, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q := query(t, link); q.Get("scope") != scope+" chip" {
		t.Fatalf("chip on asked for %q", q.Get("scope"))
	}
	browser(t, f, link)
	p, _ = a.Profile(ctx)
	if !p.HasScope(ScopeChip) || strings.Join(p.Products, ",") != "chip" || !p.HasChip() {
		t.Fatalf("with the chip scope (unknown products dropped): %+v", p)
	}

	// The product goes away: Refresh reads it again and keeps the scopes.
	f.set(func(f *fakeAuth) { f.products = []string{} })
	p, err = a.Refresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.HasChip() || !p.HasScope(ScopeChip) || p.Email != "dev@example.test" {
		t.Fatalf("after Refresh: %+v", p)
	}
	if got, _ := a.Profile(ctx); got.HasChip() {
		t.Fatalf("stored profile still has Chip: %+v", got)
	}
}

func TestChipScopeBySignInWithCode(t *testing.T) {
	f := newFakeAuth(t)
	a := f.account(newMem())
	a.WantChip = func(context.Context) bool { return true }
	if _, err := a.BeginDevice(ctx, nil); err != nil {
		t.Fatal(err) // the fake refuses any other scope
	}
	f.mu.Lock()
	got := f.lastScope
	f.mu.Unlock()
	if got != scope+" chip" {
		t.Fatalf("scope %q", got)
	}
}

func TestHasChipNeedsScopeAndProduct(t *testing.T) {
	for _, c := range []struct {
		p    Profile
		want bool
	}{
		{Profile{Scopes: []string{"chip"}, Products: []string{"chip"}}, true},
		{Profile{Scopes: []string{"chip"}, Products: []string{"chip_cloud"}}, true},
		{Profile{Scopes: []string{"chip"}}, false},
		{Profile{Products: []string{"chip"}}, false},
	} {
		if c.p.HasChip() != c.want {
			t.Errorf("%+v: %v", c.p, !c.want)
		}
	}
}

func query(t *testing.T, link string) url.Values {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}
