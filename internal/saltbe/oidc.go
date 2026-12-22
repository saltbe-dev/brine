package saltbe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// DiscoveryPath is the OpenID Connect Discovery document, under the issuer.
const DiscoveryPath = "/.well-known/openid-configuration"

const (
	metaTTL = time.Hour
	jwksTTL = time.Hour
	// jwksMinRefetch limits refetches of the key set when a token names a
	// key Brine does not know.
	jwksMinRefetch = 10 * time.Second
	// leeway is the clock skew allowed on exp and nbf.
	leeway = 30 * time.Second
)

// ErrInvalidToken is a token that failed validation (signature, alg, kid,
// iss, aud or time). It never wraps a network error.
var ErrInvalidToken = errors.New("saltbe: the token is not valid")

func invalid(why string) error { return fmt.Errorf("%w: %s", ErrInvalidToken, why) }

// metadata is the part of the OpenID Provider metadata Brine uses.
type metadata struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Userinfo      string   `json:"userinfo_endpoint"`
	JWKS          string   `json:"jwks_uri"`
	Revocation    string   `json:"revocation_endpoint"`
	Device        string   `json:"device_authorization_endpoint"`
	PKCEMethods   []string `json:"code_challenge_methods_supported"`
}

// sameOrigin reports whether u has the issuer's scheme and host (and port).
func sameOrigin(iss, u *url.URL) bool {
	return u.Scheme == iss.Scheme && strings.EqualFold(u.Host, iss.Host)
}

// checkEndpoint accepts an endpoint only on the issuer's own origin (scheme,
// host and port). There is no exception: the JWKS decides which tokens are
// accepted, and the other endpoints receive codes or tokens.
func (a *Account) checkEndpoint(name, s string) error {
	iss, err := url.Parse(a.Issuer)
	if err != nil {
		return err
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("saltbe: the %s endpoint %q is not a URL Brine can use", name, s)
	}
	if sameOrigin(iss, u) {
		return nil
	}
	return fmt.Errorf("saltbe: the %s endpoint %q is not on the issuer's host", name, s)
}

// onIssuer is checked again right before a token is sent anywhere.
func (a *Account) onIssuer(endpoint string) error {
	iss, err1 := url.Parse(a.Issuer)
	u, err2 := url.Parse(endpoint)
	if err1 != nil || err2 != nil || !sameOrigin(iss, u) {
		return errNotOnIssuer
	}
	return nil
}

// discover returns the provider metadata, cached for an hour.
func (a *Account) discover(ctx context.Context) (*metadata, error) {
	a.metaMu.Lock()
	defer a.metaMu.Unlock()
	if a.meta != nil && a.clock().Sub(a.metaAt) < metaTTL {
		return a.meta, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base()+DiscoveryPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.do(req)
	if err != nil {
		return nil, fmt.Errorf("saltbe: discovery: %w", err)
	}
	var m metadata
	if err := readJSON(resp, &m); err != nil {
		return nil, fmt.Errorf("saltbe: discovery: %w", err)
	}
	// OpenID Connect Discovery 1.0, section 4.3: the issuer in the document
	// is exactly the one that was asked for (no trailing slash forgiven).
	if m.Issuer != a.Issuer {
		return nil, fmt.Errorf("saltbe: discovery names issuer %q, not %q", m.Issuer, a.Issuer)
	}
	// Every endpoint stays on the issuer's host, so a tampered document
	// cannot send codes or tokens somewhere else.
	for _, e := range []struct{ name, url string }{
		{"authorization", m.Authorization},
		{"token", m.Token},
		{"userinfo", m.Userinfo},
		{"jwks", m.JWKS},
	} {
		if err := a.checkEndpoint(e.name, e.url); err != nil {
			return nil, err
		}
	}
	if m.Revocation != "" {
		if err := a.checkEndpoint("revocation", m.Revocation); err != nil {
			return nil, err
		}
	}
	if m.Device != "" {
		if err := a.checkEndpoint("device authorization", m.Device); err != nil {
			return nil, err
		}
	}
	if len(m.PKCEMethods) > 0 && !slices.Contains(m.PKCEMethods, "S256") {
		return nil, errors.New("saltbe: the service does not support PKCE with S256")
	}
	if strings.HasPrefix(a.Issuer, "http:") && a.Log != nil {
		a.warnOnce.Do(func() {
			a.Log.Warn("saltbe: the auth service is reached over plain http; this is only for local development", "issuer", a.Issuer)
		})
	}
	a.meta, a.metaAt = &m, a.clock()
	return a.meta, nil
}

// jwk is one key of a JSON Web Key Set. Only P-256 signing keys are used.
type jwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (k jwk) publicKey() (*ecdsa.PublicKey, bool) {
	if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" || (k.Alg != "" && k.Alg != "ES256") || (k.Use != "" && k.Use != "sig") {
		return nil, false
	}
	x, err1 := base64.RawURLEncoding.DecodeString(k.X)
	y, err2 := base64.RawURLEncoding.DecodeString(k.Y)
	if err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
		return nil, false
	}
	// ParseUncompressedPublicKey checks that the point is on the curve.
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
	if err != nil {
		return nil, false
	}
	return pub, true
}

// key returns the signing key named kid. The set is cached for an hour and
// fetched again when a token names a key that is not in it.
func (a *Account) key(ctx context.Context, m *metadata, kid string) (*ecdsa.PublicKey, error) {
	a.jwksMu.Lock()
	defer a.jwksMu.Unlock()
	fresh := a.jwks != nil && a.clock().Sub(a.jwksAt) < jwksTTL
	if k, ok := a.jwks[kid]; ok && fresh {
		return k, nil
	}
	if fresh && a.clock().Sub(a.jwksAt) < jwksMinRefetch {
		return nil, invalid("unknown key id")
	}
	if err := a.fetchJWKS(ctx, m); err != nil {
		return nil, err
	}
	if k, ok := a.jwks[kid]; ok {
		return k, nil
	}
	return nil, invalid("unknown key id")
}

func (a *Account) fetchJWKS(ctx context.Context, m *metadata) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.JWKS, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.do(req)
	if err != nil {
		return fmt.Errorf("saltbe: keys: %w", err)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := readJSON(resp, &set); err != nil {
		return fmt.Errorf("saltbe: keys: %w", err)
	}
	keys := map[string]*ecdsa.PublicKey{}
	for _, k := range set.Keys {
		if pub, ok := k.publicKey(); ok {
			if _, dup := keys[k.Kid]; !dup {
				keys[k.Kid] = pub
			}
		}
	}
	a.jwks, a.jwksAt = keys, a.clock()
	return nil
}

// audience is the aud claim: one string or a list.
type audience []string

func (au *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*au = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*au = many
	return nil
}

// claims are the registered claims Brine checks.
type claims struct {
	Iss string   `json:"iss"`
	Sub string   `json:"sub"`
	Aud audience `json:"aud"`
	Exp *float64 `json:"exp"`
	Nbf *float64 `json:"nbf"`
	// Scope is what the token was granted, space-separated.
	Scope string `json:"scope"`
}

func (c claims) expiry() time.Time { return time.Unix(int64(*c.Exp), 0) }

// verify checks a JWT access token: ES256 only, a known kid, a valid
// signature, iss equal to the issuer, aud naming this client, and exp.
func (a *Account) verify(ctx context.Context, m *metadata, token string) (claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims{}, invalid("not a signed JWT")
	}
	var h struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &h) != nil {
		return claims{}, invalid("bad header")
	}
	if h.Alg != "ES256" {
		return claims{}, invalid("alg must be ES256")
	}
	if len(h.Crit) > 0 {
		return claims{}, invalid("unsupported critical header")
	}
	if h.Kid == "" {
		return claims{}, invalid("no key id")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return claims{}, invalid("bad signature")
	}
	pub, err := a.key(ctx, m, h.Kid)
	if err != nil {
		return claims{}, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return claims{}, invalid("bad signature")
	}
	var c claims
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(pb, &c) != nil {
		return claims{}, invalid("bad claims")
	}
	if c.Iss != m.Issuer {
		return claims{}, invalid("wrong issuer")
	}
	if !slices.Contains(c.Aud, a.clientID()) {
		return claims{}, invalid("wrong audience")
	}
	now := a.clock()
	if c.Exp == nil || !now.Before(c.expiry().Add(leeway)) {
		return claims{}, invalid("expired")
	}
	if c.Nbf != nil && now.Add(leeway).Before(time.Unix(int64(*c.Nbf), 0)) {
		return claims{}, invalid("not valid yet")
	}
	return c, nil
}
