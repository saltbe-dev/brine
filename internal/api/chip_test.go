package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

// The Chip tab's frame: Brine asks Chip for a ticket with its Saltbe token,
// which never reaches the page, and takes only Chip's own /embed page.
func TestChipEmbed(t *testing.T) {
	e := newPairEnv(t)
	answer := ""
	code := 200
	var auth string
	chipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/memory/status" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.URL.Path != "/api/v1/embed/ticket" || r.Method != "POST" || r.Header.Get("Origin") != "" {
			w.WriteHeader(404)
			return
		}
		auth = r.Header.Get("Authorization")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(chipSrv.Close)
	acc := &chipAccount{p: saltbe.Profile{Email: "a@example.test", Scopes: []string{"chip"}, Products: []string{"chip"}}}
	e.srv.Chip = &chip.Service{Server: chipSrv.URL, Account: acc, Settings: e.auth.Store}
	post := func() (int, map[string]any) {
		w := e.do("POST", "127.0.0.1:7433", "/api/v1/chip/embed", e.owner, "{}")
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if strings.Contains(w.Body.String(), "Bearer") || strings.Contains(w.Body.String(), `"at"`) {
			t.Fatalf("the Saltbe token reached the page: %s", w.Body)
		}
		return w.Code, out
	}

	if c, out := post(); c != 409 || out["state"] != "off" {
		t.Fatalf("off: %d %v", c, out)
	}
	_ = e.srv.Chip.SetWanted(context.Background(), true)

	answer = `{"url":"` + chipSrv.URL + `/embed#ticket=T1","ticket":"T1","expires_in":60}`
	c, out := post()
	if c != 200 || out["url"] != chipSrv.URL+"/embed#ticket=T1" || out["ticket"] != "T1" || out["origin"] != chipSrv.URL || auth != "Bearer at" {
		t.Fatalf("frame: %d %v (auth %q)", c, out, auth)
	}

	// Not Chip's own /embed page, or a ticket that is not the address's.
	for _, bad := range []string{
		`{"url":"https://evil.example/embed#ticket=T1","ticket":"T1"}`,
		`{"url":"` + chipSrv.URL + `/login#ticket=T1","ticket":"T1"}`,
		`{"url":"` + chipSrv.URL + `/embed#ticket=T1","ticket":"T2"}`,
		`{"url":"` + chipSrv.URL + `/embed","ticket":""}`,
	} {
		answer = bad
		if c, out := post(); c != 502 || out["state"] != "unreachable" {
			t.Fatalf("%s: %d %v", bad, c, out)
		}
	}

	code, answer = 401, `{"error":"invalid_token"}`
	if c, out := post(); c != 409 || out["state"] != "sign-in" {
		t.Fatalf("401: %d %v", c, out)
	}
	code, answer = 403, `{"error":"no_product","message":"this Saltbe account does not have Chip"}`
	if c, out := post(); c != 409 || out["state"] != "no-chip" {
		t.Fatalf("403: %d %v", c, out)
	}

	// Signed in without the scope: sign in again, Chip is not asked.
	acc.p.Scopes = nil
	auth = ""
	if c, out := post(); c != 409 || out["state"] != "sign-in" || auth != "" {
		t.Fatalf("no scope: %d %v", c, out)
	}

	// A view-only device gets no frame.
	acc.p.Scopes = []string{"chip"}
	viewer := e.pairAs("view", "TV")
	if w := e.do("POST", "192.168.1.20:7433", "/api/v1/chip/embed", viewer, "{}"); w.Code != 403 {
		t.Fatalf("viewer: %d", w.Code)
	}
}

// An account that lost Chip gets the frame, to export its notes, while Chip
// says it may.
func TestChipEmbedInTheExportGrace(t *testing.T) {
	e := newPairEnv(t)
	plan := `{"ok":true,"notes":"cloud","plan_state":"export","export_until":1900000000}`
	chipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			if plan == "" {
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"error":"no_product","message":"this Saltbe account does not have Chip"}`))
				return
			}
			_, _ = w.Write([]byte(plan))
		case "/api/v1/embed/ticket":
			_, _ = w.Write([]byte(`{"url":"http://` + r.Host + `/embed#ticket=T1","ticket":"T1","expires_in":60,"plan_state":"export"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(chipSrv.Close)
	acc := &chipAccount{p: saltbe.Profile{Email: "a@example.test", Scopes: []string{"chip"}, Products: []string{}}}
	e.srv.Chip = &chip.Service{Server: chipSrv.URL, Account: acc, Settings: e.auth.Store}
	_ = e.srv.Chip.SetWanted(context.Background(), true)

	w := e.do("GET", "127.0.0.1:7433", "/api/v1/chip", e.owner, "")
	var st struct {
		Active bool `json:"active"`
		Export *struct {
			Until time.Time `json:"until"`
		} `json:"export"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.Active || st.Export == nil || st.Export.Until.Unix() != 1900000000 {
		t.Fatalf("status: %s", w.Body)
	}
	if w := e.do("POST", "127.0.0.1:7433", "/api/v1/chip/embed", e.owner, "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), `"ticket":"T1"`) {
		t.Fatalf("frame in the grace: %d %s", w.Code, w.Body)
	}
}
