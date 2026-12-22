// Package saltbe is the optional Saltbe account. Brine never needs it on your
// own computer: it is only for services hosted by Saltbe.
//
// Brine is a public OAuth 2.0 / OpenID Connect client of Saltbe's auth
// service (no client secret). It finds the endpoints with OpenID Connect
// Discovery and signs in with the browser: authorization code, PKCE (S256)
// and state, with the redirect to a one-shot listener on 127.0.0.1 and a
// port chosen by the system (RFC 8252). When the browser is on another
// computer, it signs in by code instead (RFC 8628, see device.go). The person
// picks how to sign in (Google or GitHub) on the service's own page.
//
// Access tokens are JWTs checked against the service's key set (ES256 only).
// Refresh tokens rotate: each refresh stores the new one, and refreshes run
// one at a time. Tokens are kept in the vault, never in settings or logs.
//
// The service is reached only when the owner turns this on and signs in.
// Nothing about sessions, projects or devices is ever sent.
package saltbe

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultClientID is Brine's public client id when BRINE_SALTBE_CLIENT_ID
// does not set another one. A client id is not a secret.
const DefaultClientID = "brine"

// DefaultIssuer is Saltbe's public auth service: every Brine offers the
// (optional) account. Nothing is sent to it until the person signs in.
const DefaultIssuer = "https://auth.saltbe.com"

// IssuerOr is the issuer to use for a BRINE_SALTBE_URL value: Saltbe's own
// service when it is empty. "off" stays "off" (no account).
func IssuerOr(v string) string {
	if v == "" {
		return DefaultIssuer
	}
	return v
}

// CallbackPath is the path of the loopback redirect.
const CallbackPath = "/callback"

// Profile is what Brine keeps about the signed-in account.
type Profile struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	// Plan is what Saltbe reports ("free" when it says nothing).
	Plan string `json:"plan"`
	// Scopes are what the sign-in was granted beyond the usual ones (from the
	// access token): "chip" or nothing.
	Scopes []string `json:"scopes,omitempty"`
	// Products are what the account may use beyond the plan, such as
	// "chip" (saltbe_products; only given with the chip scope).
	Products []string  `json:"products,omitempty"`
	SignedIn time.Time `json:"signed_in"`
}

// HasScope reports whether the sign-in was granted scope s.
func (p Profile) HasScope(s string) bool { return slices.Contains(p.Scopes, s) }

// HasChip reports whether the account may use Chip: the chip scope was
// granted and Saltbe lists Chip among its products. Chip's own server checks
// this again on every call; Brine only uses it to decide what to show.
func (p Profile) HasChip() bool {
	return p.HasScope(ScopeChip) && (slices.Contains(p.Products, "chip") || slices.Contains(p.Products, "chip_cloud"))
}

// Secrets stores the tokens (the vault). Get fails when there is no value.
type Secrets interface {
	Get(ctx context.Context, name string) ([]byte, error)
	Put(ctx context.Context, name string, plaintext []byte) error
	Delete(ctx context.Context, name string) error
}

// Settings stores the profile (plain settings; no secrets).
type Settings interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

// scope is what Brine asks for. offline_access: the service gives a refresh
// token only when asked, and its access tokens last minutes.
const scope = "openid email profile offline_access"

// ScopeChip lets Brine use Chip with the account. It is asked for only when
// the person turned Chip on (WantChip).
const ScopeChip = "chip"

const (
	secretTokens = "saltbe.tokens"
	settingKey   = "saltbe.profile"
	stateTTL     = 10 * time.Minute
	maxPending   = 5
	// refreshMargin renews an access token this long before it expires.
	refreshMargin = time.Minute
)

// Errors.
var (
	ErrOff        = errors.New("the Saltbe account is turned off on this Brine")
	ErrBadState   = errors.New("this sign-in link expired or was already used; start again")
	ErrCancelled  = errors.New("the Saltbe sign-in was cancelled")
	ErrSignedOut  = errors.New("not signed in to Saltbe")
	ErrNotRevoked = errors.New("saltbe: signed out on this computer, but the service did not confirm the sign-out")
)

// Account signs in and out. Safe for concurrent use.
type Account struct {
	// Issuer is the auth service (see IssuerOr for BRINE_SALTBE_URL). Empty
	// or "off": no account.
	Issuer string
	// ClientID is Brine's public client id (BRINE_SALTBE_CLIENT_ID); empty
	// means DefaultClientID.
	ClientID string
	Secrets  Secrets
	Settings Settings
	// Log gets warnings (nil: none). Tokens and codes are never logged.
	Log *slog.Logger
	// WantChip (nil: never) says whether a sign-in also asks for the chip
	// scope: only when the person turned Chip on.
	WantChip func(ctx context.Context) bool

	// The HTTP client is built here and cannot be swapped: certificate and
	// hostname checks are always on (see transport.go).
	httpOnce sync.Once
	httpc    *http.Client
	roots    *x509.CertPool // tests: trust a test server's certificate
	timeout  time.Duration  // tests: shorter than defaultTimeout
	stateTTL time.Duration  // tests: shorter than stateTTL
	// pollEvery (tests) replaces the interval of a sign-in by code.
	pollEvery time.Duration

	mu      sync.Mutex
	pending map[string]*pending
	device  *deviceSignIn

	warnOnce sync.Once

	metaMu sync.Mutex
	meta   *metadata
	metaAt time.Time

	jwksMu sync.Mutex
	jwks   map[string]*ecdsa.PublicKey
	jwksAt time.Time

	// tokenMu serializes everything that reads and replaces the stored
	// tokens: a rotating refresh token must never be sent twice.
	tokenMu sync.Mutex

	now func() time.Time // tests
}

type pending struct {
	verifier, redirect string
	stop               func()
}

// Enabled reports whether an account service is configured.
func (a *Account) Enabled() bool {
	return a != nil && a.Issuer != "" && a.Issuer != "off" && ValidIssuer(a.Issuer) == nil
}

// ValidIssuer accepts https URLs, and http only on a loopback host
// (127.0.0.1, ::1 or localhost: local development of the auth service).
func ValidIssuer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("saltbe: %q is not an issuer URL", s)
	}
	if u.Scheme == "https" || (u.Scheme == "http" && isLoopbackName(u.Hostname())) {
		return nil
	}
	return fmt.Errorf("saltbe: the issuer must use https")
}

// isLoopbackName is the only hosts where plain http is allowed.
func isLoopbackName(h string) bool { return h == "127.0.0.1" || h == "::1" || h == "localhost" }

func (a *Account) base() string { return strings.TrimRight(a.Issuer, "/") }

func (a *Account) clientID() string {
	if a.ClientID != "" {
		return a.ClientID
	}
	return DefaultClientID
}

// scope is what a sign-in asks for now.
func (a *Account) scope(ctx context.Context) string {
	if a.WantChip != nil && a.WantChip(ctx) {
		return scope + " " + ScopeChip
	}
	return scope
}

func (a *Account) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// isLoopbackURL reports whether s is an http URL on this computer.
func isLoopbackURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.User != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
}

// Begin starts a sign-in and returns the URL to open in the browser. It
// listens on 127.0.0.1 (a port the system picks) for the redirect, for ten
// minutes at most. When the redirect comes, done is called with the result
// and the browser is sent to back (Brine's own page on this computer) with
// ?saltbe=ok, failed or cancelled.
func (a *Account) Begin(ctx context.Context, back string, done func(Profile, error)) (string, error) {
	if !a.Enabled() {
		return "", ErrOff
	}
	if !isLoopbackURL(back) {
		return "", errors.New("saltbe: the page to come back to must be on this computer")
	}
	m, err := a.discover(ctx)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	if len(a.pending) >= maxPending {
		a.mu.Unlock()
		return "", errors.New("saltbe: too many sign-ins in progress; wait a few minutes")
	}
	a.mu.Unlock()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	host := ln.Addr().String()
	redirect := "http://" + host + CallbackPath
	state, verifier := random(24), random(48)
	srv := &http.Server{
		Handler:           a.callback(host, state, back, done),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		// Long enough for the code exchange, the key set and userinfo.
		WriteTimeout:   4 * defaultTimeout,
		IdleTimeout:    5 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	var once sync.Once
	var timer *time.Timer
	stop := func() {
		once.Do(func() {
			if timer != nil {
				timer.Stop()
			}
			go func() {
				c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = srv.Shutdown(c)
			}()
		})
	}
	a.mu.Lock()
	if a.pending == nil {
		a.pending = map[string]*pending{}
	}
	a.pending[state] = &pending{verifier: verifier, redirect: redirect, stop: stop}
	ttl := a.stateTTL
	if ttl <= 0 {
		ttl = stateTTL
	}
	timer = time.AfterFunc(ttl, func() {
		a.take(state)
		stop()
	})
	a.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()

	sum := sha256.Sum256([]byte(verifier))
	au, err := url.Parse(m.Authorization)
	if err != nil {
		stop()
		return "", err
	}
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", a.clientID())
	q.Set("redirect_uri", redirect)
	q.Set("scope", a.scope(ctx))
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	au.RawQuery = q.Encode()
	return au.String(), nil
}

// take removes and returns a pending sign-in (each state is used once).
func (a *Account) take(state string) (*pending, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.pending[state]
	delete(a.pending, state)
	return p, ok
}

// callback serves the loopback redirect of one sign-in.
func (a *Account) callback(host, state, back string, done func(Profile, error)) http.Handler {
	var used atomic.Bool
	finish := func(w http.ResponseWriter, r *http.Request, p Profile, err error) {
		if done != nil {
			done(p, err)
		}
		result := "ok"
		switch {
		case errors.Is(err, ErrCancelled):
			result = "cancelled"
		case err != nil:
			result = "failed"
		}
		http.Redirect(w, r, back+"?saltbe="+result, http.StatusSeeOther)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet || r.URL.Path != CallbackPath || r.Host != host {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		// A wrong state is ignored: it cannot end the real sign-in.
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "This is not the sign-in Brine is waiting for. Start again from Brine.", http.StatusBadRequest)
			return
		}
		// One valid callback, no more: a second one (a replay, or a double
		// load while the first is still exchanging the code) is turned away.
		if !used.CompareAndSwap(false, true) {
			http.Error(w, "This sign-in was already used. Start again from Brine.", http.StatusBadRequest)
			return
		}
		if q.Get("error") != "" {
			if p, ok := a.take(state); ok {
				p.stop()
			}
			finish(w, r, Profile{}, ErrCancelled)
			return
		}
		p, err := a.Finish(r.Context(), state, q.Get("code"))
		finish(w, r, p, err)
	})
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

// stored is what the vault keeps. Older versions stored the raw token
// response; it reads as an expired access token with its refresh token.
type stored struct {
	Access  string    `json:"access_token"`
	Refresh string    `json:"refresh_token,omitempty"`
	Expiry  time.Time `json:"expires_at"`
}

// postForm posts to the token or revocation endpoint. Both get a code or a
// token in the body, so both must be on the issuer's host.
func (a *Account) postForm(ctx context.Context, endpoint string, form url.Values, v any) error {
	if err := a.onIssuer(endpoint); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := a.do(req)
	if err != nil {
		return err
	}
	return readJSON(resp, v)
}

func (t tokenResponse) check() error {
	if t.AccessToken == "" || !strings.EqualFold(t.TokenType, "bearer") {
		return errors.New("saltbe: no access token in the answer")
	}
	return nil
}

// Finish completes a sign-in with the code from the redirect, checks the
// access token, stores the tokens in the vault and returns the profile.
func (a *Account) Finish(ctx context.Context, state, code string) (Profile, error) {
	if !a.Enabled() {
		return Profile{}, ErrOff
	}
	p, ok := a.take(state) // single use, even when it fails
	if !ok {
		return Profile{}, ErrBadState
	}
	p.stop()
	if code == "" {
		return Profile{}, ErrBadState
	}
	m, err := a.discover(ctx)
	if err != nil {
		return Profile{}, err
	}
	var t tokenResponse
	if err := a.postForm(ctx, m.Token, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.redirect},
		"client_id":     {a.clientID()},
		"code_verifier": {p.verifier},
	}, &t); err != nil {
		return Profile{}, err
	}
	return a.signedIn(ctx, m, t)
}

// signedIn checks the tokens of a completed sign-in and keeps them.
func (a *Account) signedIn(ctx context.Context, m *metadata, t tokenResponse) (Profile, error) {
	if err := t.check(); err != nil {
		return Profile{}, err
	}
	c, err := a.verify(ctx, m, t.AccessToken)
	if err != nil {
		return Profile{}, err
	}
	prof, err := a.userinfo(ctx, m, t.AccessToken)
	if err != nil {
		return Profile{}, err
	}
	prof.Scopes = extraScopes(c.Scope)
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	if err := a.save(ctx, stored{Access: t.AccessToken, Refresh: t.RefreshToken, Expiry: c.expiry()}); err != nil {
		return Profile{}, err
	}
	prof.SignedIn = time.Now().UTC()
	pj, _ := json.Marshal(prof)
	if err := a.Settings.SetSetting(ctx, settingKey, string(pj)); err != nil {
		return Profile{}, err
	}
	return prof, nil
}

func (a *Account) userinfo(ctx context.Context, m *metadata, access string) (Profile, error) {
	if err := a.onIssuer(m.Userinfo); err != nil {
		return Profile{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.Userinfo, nil)
	if err != nil {
		return Profile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	resp, err := a.do(req)
	if err != nil {
		return Profile{}, err
	}
	var u struct {
		Email    string   `json:"email"`
		Name     string   `json:"name"`
		Plan     string   `json:"saltbe_plan"`
		Products []string `json:"saltbe_products"`
	}
	if err := readJSON(resp, &u); err != nil {
		return Profile{}, err
	}
	if u.Email == "" {
		return Profile{}, errors.New("saltbe: the account has no email")
	}
	if u.Plan == "" {
		u.Plan = "free"
	}
	return Profile{Email: u.Email, Name: u.Name, Plan: u.Plan, Products: knownProducts(u.Products)}, nil
}

// extraScopes are the granted scopes beyond the ones every sign-in has.
func extraScopes(granted string) []string {
	var out []string
	for _, s := range strings.Fields(granted) {
		if !slices.Contains(strings.Fields(scope), s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// knownProducts keeps the product names Brine knows (unknown ones are
// ignored, as Saltbe asks).
func knownProducts(in []string) []string {
	var out []string
	for _, p := range in {
		if (p == "chip" || p == "chip_cloud") && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Refresh reads the account's plan and products again (they change when the
// person pays or stops paying) and keeps them in the profile.
func (a *Account) Refresh(ctx context.Context) (Profile, error) {
	old, ok := a.Profile(ctx)
	if !ok {
		return Profile{}, ErrSignedOut
	}
	access, err := a.AccessToken(ctx)
	if err != nil {
		return Profile{}, err
	}
	m, err := a.discover(ctx)
	if err != nil {
		return Profile{}, err
	}
	p, err := a.userinfo(ctx, m, access)
	if err != nil {
		return Profile{}, err
	}
	p.Scopes, p.SignedIn = old.Scopes, old.SignedIn
	pj, _ := json.Marshal(p)
	if err := a.Settings.SetSetting(ctx, settingKey, string(pj)); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func (a *Account) save(ctx context.Context, t stored) error {
	raw, _ := json.Marshal(t)
	return a.Secrets.Put(ctx, secretTokens, raw)
}

func (a *Account) load(ctx context.Context) (stored, bool) {
	if a.Secrets == nil {
		return stored{}, false
	}
	raw, err := a.Secrets.Get(ctx, secretTokens)
	if err != nil || len(raw) == 0 {
		return stored{}, false
	}
	var t stored
	if json.Unmarshal(raw, &t) != nil || (t.Access == "" && t.Refresh == "") {
		return stored{}, false
	}
	return t, true
}

// forget deletes the tokens and the profile on this computer.
func (a *Account) forget(ctx context.Context) error {
	if a.Secrets != nil {
		if err := a.Secrets.Delete(ctx, secretTokens); err != nil {
			return err
		}
	}
	if a.Settings != nil {
		return a.Settings.SetSetting(ctx, settingKey, "")
	}
	return nil
}

// AccessToken returns a valid access token, refreshing it when it is about
// to expire. Refreshes run one at a time: callers that wait get the token
// the first one stored. When the service refuses the refresh token the
// account is signed out on this computer and ErrSignedOut is returned.
func (a *Account) AccessToken(ctx context.Context) (string, error) {
	if !a.Enabled() {
		return "", ErrOff
	}
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	t, ok := a.load(ctx)
	if !ok {
		return "", ErrSignedOut
	}
	if t.Access != "" && a.clock().Add(refreshMargin).Before(t.Expiry) {
		return t.Access, nil
	}
	if t.Refresh == "" {
		_ = a.forget(ctx)
		return "", ErrSignedOut
	}
	m, err := a.discover(ctx)
	if err != nil {
		return "", err
	}
	var r tokenResponse
	err = a.postForm(ctx, m.Token, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {t.Refresh},
		"client_id":     {a.clientID()},
	}, &r)
	var oe *oauthError
	if errors.As(err, &oe) && (oe.Code == "invalid_grant" || oe.Code == "invalid_client" || oe.Code == "unauthorized_client") {
		_ = a.forget(ctx)
		return "", fmt.Errorf("%w: %w", ErrSignedOut, err)
	}
	if err != nil {
		return "", err
	}
	// The old refresh token is spent now: keep the new one whatever happens.
	if r.RefreshToken != "" {
		t.Refresh = r.RefreshToken
	}
	t.Access, t.Expiry = "", time.Time{}
	if err := r.check(); err != nil {
		_ = a.save(ctx, t)
		return "", err
	}
	c, err := a.verify(ctx, m, r.AccessToken)
	if errors.Is(err, ErrInvalidToken) {
		// The service handed out a token that does not check out: stop here.
		_ = a.forget(ctx)
		return "", fmt.Errorf("%w: %w", ErrSignedOut, err)
	}
	if err != nil {
		_ = a.save(ctx, t)
		return "", err
	}
	t.Access, t.Expiry = r.AccessToken, c.expiry()
	if err := a.save(ctx, t); err != nil {
		return "", err
	}
	return t.Access, nil
}

// Profile returns the signed-in account, if any.
func (a *Account) Profile(ctx context.Context) (Profile, bool) {
	if a == nil || a.Settings == nil {
		return Profile{}, false
	}
	v, ok, err := a.Settings.Setting(ctx, settingKey)
	if err != nil || !ok || v == "" {
		return Profile{}, false
	}
	var p Profile
	if json.Unmarshal([]byte(v), &p) != nil || p.Email == "" {
		return Profile{}, false
	}
	return p, true
}

// SignOut revokes the tokens at the service (RFC 7009) and forgets the
// account on this computer (tokens and profile). The local tokens are
// deleted even when the service cannot be reached; then the error wraps
// ErrNotRevoked.
func (a *Account) SignOut(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	var revokeErr error
	if t, ok := a.load(ctx); ok && a.Enabled() {
		revokeErr = a.revoke(ctx, t)
	}
	if err := a.forget(ctx); err != nil {
		return err
	}
	if revokeErr != nil {
		return fmt.Errorf("%w: %w", ErrNotRevoked, revokeErr)
	}
	return nil
}

func (a *Account) revoke(ctx context.Context, t stored) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	m, err := a.discover(ctx)
	if err != nil {
		return err
	}
	if m.Revocation == "" {
		return errors.New("saltbe: the service has no revocation endpoint")
	}
	// Revoking the refresh token ends the whole grant (RFC 7009, section 2.1),
	// access tokens included; the access token is sent only when it is alone.
	token, hint := t.Refresh, "refresh_token"
	if token == "" {
		token, hint = t.Access, "access_token"
	}
	return a.postForm(ctx, m.Revocation, url.Values{
		"token":           {token},
		"token_type_hint": {hint},
		"client_id":       {a.clientID()},
	}, nil)
}
