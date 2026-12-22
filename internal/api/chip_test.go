package api

import (
	"context"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/saltbe"
)

type chipAccount struct{ p saltbe.Profile }

func (a *chipAccount) Enabled() bool                                   { return true }
func (a *chipAccount) Profile(context.Context) (saltbe.Profile, bool)  { return a.p, a.p.Email != "" }
func (a *chipAccount) Refresh(context.Context) (saltbe.Profile, error) { return a.p, nil }
func (a *chipAccount) AccessToken(context.Context) (string, error)     { return "at", nil }

func TestChipRoutes(t *testing.T) {
	e := newPairEnv(t)
	// Not offered: nothing to turn on.
	if w := e.do("GET", "127.0.0.1:7433", "/api/v1/chip", e.owner, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"available":false`) {
		t.Fatalf("status when off: %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", "127.0.0.1:7433", "/api/v1/chip", e.owner, `{"on":true}`); w.Code != 400 {
		t.Fatalf("turning on when not offered: %d", w.Code)
	}

	acc := &chipAccount{p: saltbe.Profile{Email: "a@example.test"}}
	e.srv.Chip = &chip.Service{Server: "https://chip.example.test", AccountPage: "https://auth.example.test/account",
		Account: acc, Settings: e.auth.Store}
	// Turning it on without the chip scope asks the page to sign in again.
	w := e.do("PUT", "127.0.0.1:7433", "/api/v1/chip", e.owner, `{"on":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"sign_in":true`) || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	if !e.srv.Chip.Wanted(context.Background()) || e.srv.Chip.Active(context.Background()) {
		t.Fatal("wanted, but not active without the scope and the product")
	}
	// Granted, but the account has no Chip: shown, not used.
	acc.p.Scopes = []string{"chip"}
	w = e.do("GET", "127.0.0.1:7433", "/api/v1/chip", e.owner, "")
	if !strings.Contains(w.Body.String(), `"scope":true`) || !strings.Contains(w.Body.String(), `"has_chip":false`) ||
		!strings.Contains(w.Body.String(), `"account_page":"https://auth.example.test/account"`) {
		t.Fatalf("no product: %s", w.Body)
	}

	// View-only devices cannot turn it on or off.
	lan := "192.168.1.20:7433"
	viewer := e.pairAs("view", "TV")
	if w := e.do("PUT", lan, "/api/v1/chip", viewer, `{"on":false}`); w.Code != 403 {
		t.Fatalf("viewer: %d", w.Code)
	}
	if w := e.do("PUT", "127.0.0.1:7433", "/api/v1/chip", e.owner, `{"on":false}`); w.Code != 200 || e.srv.Chip.Wanted(context.Background()) {
		t.Fatalf("off: %d %s", w.Code, w.Body)
	}
}
