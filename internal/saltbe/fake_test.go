package saltbe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Everything here is made up: the client id, the issuer and the keys, which
// are generated for each test.
const testClient = "test-client"

func newTestLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

// mem is the vault and the settings.
type mem struct {
	mu sync.Mutex
	m  map[string]string
}

func newMem() *mem { return &mem{m: map[string]string{}} }

var errNoSecret = errors.New("not found")

func (s *mem) Get(_ context.Context, k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m["secret:"+k]
	if !ok {
		return nil, errNoSecret
	}
	return []byte(v), nil
}
func (s *mem) Put(_ context.Context, k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m["secret:"+k] = string(v)
	return nil
}
func (s *mem) Delete(_ context.Context, k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, "secret:"+k)
	return nil
}
func (s *mem) Setting(_ context.Context, k string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}
func (s *mem) SetSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}
func (s *mem) get(k string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}
func (s *mem) dump() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.m)
	return string(b)
}

// fakeAuth is a small OAuth 2.0 / OpenID Connect server: discovery, JWKS,
// authorization code with PKCE, rotating refresh tokens with reuse
// detection, userinfo and revocation.
type fakeAuth struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	keys      map[string]*ecdsa.PrivateKey
	published []string // kids in the JWKS
	signKid   string   // kid the next tokens are signed with
	ttl       time.Duration
	tamper    func(header, claims map[string]any) // changes the next access tokens
	meta      func(m map[string]any)              // changes the discovery document
	codes     map[string]authCode
	refresh   map[string]string // refresh token -> "live", "used", "revoked"
	access    map[string]bool
	n         int
	challenge string // last code_challenge seen (tests may change it)
	revoked   []url.Values
	reused    bool

	// Per path: answer with a padded (too large) body, answer late, or
	// redirect elsewhere. urls is every request line the server saw.
	huge     map[string]bool
	slow     map[string]time.Duration
	redirect map[string]string
	urls     []string
	stop     chan struct{}

	// lastScope is the scope of the last sign-in (put in its tokens);
	// products is what userinfo lists with the chip scope.
	lastScope string
	products  []string

	// Sign-in by code: the answers to the next polls ("ok" gives tokens).
	device []string
	polls  int

	jwksHits     atomic.Int32
	refreshCalls atomic.Int32
	inRefresh    atomic.Int32
	maxInRefresh atomic.Int32
}

type authCode struct{ redirect, challenge string }

func newFakeAuth(t *testing.T) *fakeAuth { return startFakeAuth(t, false) }

// newFakeAuthTLS serves https with httptest's certificate (for 127.0.0.1).
func newFakeAuthTLS(t *testing.T) *fakeAuth { return startFakeAuth(t, true) }

func startFakeAuth(t *testing.T, useTLS bool) *fakeAuth {
	f := &fakeAuth{t: t, keys: map[string]*ecdsa.PrivateKey{}, ttl: time.Hour,
		codes: map[string]authCode{}, refresh: map[string]string{}, access: map[string]bool{},
		huge: map[string]bool{}, slow: map[string]time.Duration{}, redirect: map[string]string{}, stop: make(chan struct{})}
	f.addKey("k1", true)
	f.signKid = "k1"
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+DiscoveryPath, f.discovery)
	mux.HandleFunc("GET /jwks", f.jwks)
	mux.HandleFunc("GET /authorize", f.authorize)
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("POST /device", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != testClient || (r.Form.Get("scope") != scope && r.Form.Get("scope") != scope+" chip") {
			oauthErr(w, "invalid_request")
			return
		}
		f.set(func(f *fakeAuth) { f.lastScope = r.Form.Get("scope") })
		_, _ = fmt.Fprintf(w, `{"device_code":"dc-secret","user_code":"BCDF-GHJK","verification_uri":"%[1]s/go",
			"verification_uri_complete":"%[1]s/go?code=BCDF-GHJK","expires_in":600,"interval":5}`, f.srv.URL)
	})
	mux.HandleFunc("GET /userinfo", f.userinfo)
	mux.HandleFunc("POST /revoke", f.revoke)
	f.srv = httptest.NewUnstartedServer(f.hooks(mux))
	if useTLS {
		f.srv.StartTLS()
	} else {
		f.srv.Start()
	}
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { close(f.stop) }) // runs first: ends slow answers
	return f
}

func (f *fakeAuth) hooks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.urls = append(f.urls, r.URL.String())
		huge, slow, to := f.huge[r.URL.Path], f.slow[r.URL.Path], f.redirect[r.URL.Path]
		f.mu.Unlock()
		if slow > 0 {
			select {
			case <-time.After(slow):
			case <-r.Context().Done():
				return
			case <-f.stop:
				return
			}
		}
		switch {
		case to != "":
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
		case huge:
			// Valid JSON, just too big.
			_, _ = fmt.Fprintf(w, `{"pad":%q}`, strings.Repeat("x", 100<<10))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (f *fakeAuth) addKey(kid string, publish bool) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[kid] = k
	if publish {
		f.published = append(f.published, kid)
	}
	return k
}

func (f *fakeAuth) set(fn func(f *fakeAuth)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeAuth) discovery(w http.ResponseWriter, _ *http.Request) {
	u := f.srv.URL
	m := map[string]any{
		"issuer": u, "authorization_endpoint": u + "/authorize", "token_endpoint": u + "/token",
		"userinfo_endpoint": u + "/userinfo", "jwks_uri": u + "/jwks", "revocation_endpoint": u + "/revoke",
		"device_authorization_endpoint":    u + "/device",
		"code_challenge_methods_supported": []string{"S256"},
	}
	f.mu.Lock()
	if f.meta != nil {
		f.meta(m)
	}
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(m)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fakeAuth) jwks(w http.ResponseWriter, _ *http.Request) {
	f.jwksHits.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := []map[string]string{}
	for _, kid := range f.published {
		k := f.keys[kid]
		x, y := make([]byte, 32), make([]byte, 32)
		k.X.FillBytes(x)
		k.Y.FillBytes(y)
		keys = append(keys, map[string]string{"kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig", "kid": kid, "x": b64(x), "y": b64(y)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

// mint signs a JWT. Call with f.mu held.
func (f *fakeAuth) mint(header, claims map[string]any) string {
	sign := header["_signWith"]
	delete(header, "_signWith")
	hb, _ := json.Marshal(header)
	if sign != nil {
		header["_signWith"] = sign
	}
	cb, _ := json.Marshal(claims)
	input := b64(hb) + "." + b64(cb)
	if header["alg"] != "ES256" {
		return input + "."
	}
	kid := fmt.Sprint(header["kid"])
	if other, ok := header["_signWith"]; ok { // a key other than the one named
		kid = fmt.Sprint(other)
	}
	key, ok := f.keys[kid]
	if !ok {
		key = f.keys["k1"]
	}
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64(sig)
}

// issue makes a new token pair. Call with f.mu held.
func (f *fakeAuth) issue() map[string]any {
	f.n++
	h := map[string]any{"alg": "ES256", "kid": f.signKid, "typ": "at+jwt"}
	c := map[string]any{"iss": f.srv.URL, "aud": testClient, "sub": "user-1", "exp": time.Now().Add(f.ttl).Unix(), "jti": fmt.Sprint(f.n),
		"scope": f.lastScope}
	if f.tamper != nil {
		f.tamper(h, c)
	}
	at, rt := f.mint(h, c), fmt.Sprintf("rt-%d", f.n)
	f.access[at] = true
	f.refresh[rt] = "live"
	return map[string]any{"access_token": at, "refresh_token": rt, "token_type": "Bearer", "expires_in": int(f.ttl.Seconds())}
}

func (f *fakeAuth) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != testClient || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
		http.Error(w, "bad request", 400)
		return
	}
	f.mu.Lock()
	f.n++
	code := fmt.Sprintf("code-%d", f.n)
	f.challenge = q.Get("code_challenge")
	f.lastScope = q.Get("scope")
	f.codes[code] = authCode{redirect: q.Get("redirect_uri"), challenge: f.challenge}
	f.mu.Unlock()
	http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
}

func oauthErr(w http.ResponseWriter, code string) {
	w.WriteHeader(400)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, code)
}

func (f *fakeAuth) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.Form.Get("client_id") != testClient || r.Form.Get("client_secret") != "" {
		oauthErr(w, "invalid_client")
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		f.mu.Lock()
		defer f.mu.Unlock()
		c, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || c.redirect != r.Form.Get("redirect_uri") || b64(sum[:]) != f.challenge {
			oauthErr(w, "invalid_grant")
			return
		}
		_ = json.NewEncoder(w).Encode(f.issue())
	case deviceGrant:
		f.mu.Lock()
		defer f.mu.Unlock()
		f.polls++
		next := "authorization_pending"
		if len(f.device) > 0 {
			next, f.device = f.device[0], f.device[1:]
		}
		switch {
		case r.Form.Get("device_code") != "dc-secret":
			oauthErr(w, "invalid_grant")
		case next == "ok":
			_ = json.NewEncoder(w).Encode(f.issue())
		case next == "down":
			http.Error(w, "bad gateway", http.StatusBadGateway)
		default:
			oauthErr(w, next)
		}
	case "refresh_token":
		f.refreshCalls.Add(1)
		n := f.inRefresh.Add(1)
		defer f.inRefresh.Add(-1)
		for {
			m := f.maxInRefresh.Load()
			if n <= m || f.maxInRefresh.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond) // widen any race
		f.mu.Lock()
		defer f.mu.Unlock()
		rt := r.Form.Get("refresh_token")
		switch f.refresh[rt] {
		case "live":
			f.refresh[rt] = "used"
			_ = json.NewEncoder(w).Encode(f.issue())
		case "used":
			// Reuse: end the whole session, as a rotating server does.
			f.reused = true
			for k := range f.refresh {
				f.refresh[k] = "revoked"
			}
			oauthErr(w, "invalid_grant")
		default:
			oauthErr(w, "invalid_grant")
		}
	default:
		oauthErr(w, "unsupported_grant_type")
	}
}

func (f *fakeAuth) userinfo(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	chip := strings.Contains(" "+f.lastScope+" ", " chip ")
	products := f.products
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(401)
		return
	}
	u := map[string]any{"sub": "user-1", "email": "dev@example.test", "name": "Dev", "saltbe_plan": "cloud"}
	if chip && products != nil {
		u["saltbe_products"] = products
	}
	_ = json.NewEncoder(w).Encode(u)
}

func (f *fakeAuth) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, r.Form)
	if _, ok := f.refresh[r.Form.Get("token")]; ok {
		f.refresh[r.Form.Get("token")] = "revoked"
	}
}

func (f *fakeAuth) account(m *mem) *Account {
	a := &Account{Issuer: f.srv.URL, ClientID: testClient, Secrets: m, Settings: m}
	if f.srv.TLS != nil {
		a.roots = x509.NewCertPool()
		a.roots.AddCert(f.srv.Certificate())
	}
	return a
}

const back = "http://127.0.0.1:7433/settings/account"

// browser follows redirects like a browser would, up to the page Brine
// sends it back to, and returns where it ended.
func browser(t *testing.T, f *fakeAuth, link string) (*http.Response, []string) {
	t.Helper()
	var seen []string
	c := &http.Client{Transport: f.srv.Client().Transport, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		seen = append(seen, r.URL.String())
		if strings.HasPrefix(r.URL.String(), back) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := c.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp, seen
}

// signIn runs a whole sign-in through the loopback listener.
func signIn(t *testing.T, f *fakeAuth, a *Account) Profile {
	t.Helper()
	var got Profile
	var gotErr error
	link, err := a.Begin(context.Background(), back, func(p Profile, err error) { got, gotErr = p, err })
	if err != nil {
		t.Fatal(err)
	}
	resp, _ := browser(t, f, link)
	if loc := resp.Header.Get("Location"); loc != back+"?saltbe=ok" || gotErr != nil {
		t.Fatalf("sign-in ended at %q: %v", loc, gotErr)
	}
	return got
}
