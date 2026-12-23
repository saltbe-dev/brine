package gunter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"

	"github.com/LucasUltremare/brine/internal/store"
)

// The sessions reach the servers Gunter guards at Brine's MCP endpoint,
// under PathPrefix, with a token of their own (orch.Tokens.Gunter). Brine
// checks the token, the project's mode and Gunter's health on every call,
// then passes the call to Gunter's /mcp/NAME with Gunter's http token,
// which never enters a session. Gunter down: the call is denied, never
// sent anywhere else.

// PathPrefix is where the servers are on Brine's MCP endpoint.
const PathPrefix = "/gunter/mcp/"

// maxMCPBody bounds one call from a session.
const maxMCPBody = 4 << 20

// Proxy serves PathPrefix.
type Proxy struct {
	M *Manager
	// Session is the session a token was made for (false: no such token).
	Session func(ctx context.Context, token string) (store.Session, bool)
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, PathPrefix)
	if !ok || !serverNameRe.MatchString(name) {
		jsonErr(w, http.StatusNotFound, "no such server")
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	x, ok := p.Session(r.Context(), strings.TrimSpace(tok))
	if tok == "" || !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="brine-gunter"`)
		jsonErr(w, http.StatusUnauthorized, "unknown token")
		return
	}
	names, err := p.M.Route(r.Context(), x.ProjectID)
	if errors.Is(err, ErrDenied) {
		jsonErr(w, http.StatusServiceUnavailable, ErrDenied.Error())
		return
	}
	if err != nil || !slices.Contains(names, name) {
		jsonErr(w, http.StatusNotFound, "no such server")
		return
	}
	httpTok, err := p.M.HTTPToken(r.Context())
	if err != nil {
		jsonErr(w, http.StatusServiceUnavailable, ErrDenied.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMCPBody)
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme, out.URL.Host, out.URL.Path, out.URL.RawPath, out.URL.RawQuery = "http", Address, "/mcp/"+name, "", ""
			out.Host = Address
			keep := http.Header{}
			for _, k := range []string{"Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-Id", "Content-Length"} {
				if v := pr.In.Header.Values(k); len(v) > 0 {
					keep[k] = v
				}
			}
			keep.Set("Authorization", "Bearer "+httpTok)
			out.Header = keep
		},
		Transport:     p.M.stream.Transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			jsonErr(w, http.StatusServiceUnavailable, ErrDenied.Error())
		},
	}
	rp.ServeHTTP(w, r)
}
