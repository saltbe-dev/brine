package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/LucasUltremare/brine/internal/accounts"
	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/term"
)

// Settings → Accounts. Secrets come in (PUT) and never go out: no response,
// event or log line carries one.

func (s *Server) accountsReady(w http.ResponseWriter) bool {
	if s.Accounts == nil {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("accounts are not available")))
		return false
	}
	return true
}

func accountErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, accounts.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, accounts.ErrInput):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, accounts.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeErr(w, err)
	}
}

func (s *Server) publishAccounts(ctx context.Context) {
	if s.Hub != nil {
		s.Hub.Publish(accounts.EventChanged, s.Accounts.List(ctx))
	}
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	if s.accountsReady(w) {
		writeJSON(w, 200, s.Accounts.List(r.Context()))
	}
}

// viaPublicTunnel reports whether the request came through the Cloudflare
// hostname. Cloudflare terminates TLS, so a secret sent that way would leave
// this machine in plain text on Cloudflare's servers.
func (s *Server) viaPublicTunnel(r *http.Request) bool {
	if s.Net == nil {
		return false
	}
	h := s.Net.Status().Cloudflare.Hostname
	if h == "" {
		return false
	}
	host := r.Host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		host = hp
	}
	return strings.EqualFold(host, h)
}

func (s *Server) putAccount(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	if s.viaPublicTunnel(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "for safety, tokens can't be added through Cloudflare Tunnel. Use this computer, your local network or Tailscale."})
		return
	}
	var req struct {
		Method string `json:"method"`
		Secret string `json:"secret"`
	}
	// A JSON error message could quote part of the body: keep it generic.
	b, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil || json.Unmarshal(b, &req) != nil {
		clear(b)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send {\"method\": ..., \"secret\": ...}"})
		return
	}
	clear(b)
	info, err := s.Accounts.SetSecret(r.Context(), r.PathValue("id"), req.Method, req.Secret)
	req.Secret = ""
	if err != nil {
		accountErr(w, err)
		return
	}
	s.log("account connected", "account", info.ID, "method", info.Method, "by", IdentityFrom(r.Context()).Name)
	s.publishAccounts(r.Context())
	writeJSON(w, 200, info)
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.Accounts.Remove(r.Context(), id); err != nil {
		accountErr(w, err)
		return
	}
	s.log("account disconnected", "account", id, "by", IdentityFrom(r.Context()).Name)
	s.publishAccounts(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// putAccountModel chooses the model a CLI starts with in new sessions.
func (s *Server) putAccountModel(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	info, err := s.Accounts.SetModel(r.Context(), r.PathValue("id"), req.Model)
	if err != nil {
		accountErr(w, err)
		return
	}
	s.publishAccounts(r.Context())
	writeJSON(w, 200, info)
}

// loginSpec starts a sign-in. One that is still marked open but whose
// container is gone (its terminal was killed) is closed first; a fresh one
// gets 30 s for its container to appear.
func (s *Server) loginSpec(ctx context.Context, id string) (env.Spec, error) {
	spec, err := s.Accounts.LoginSpec(id)
	if !errors.Is(err, accounts.ErrBusy) {
		return spec, err
	}
	name, since, ok := s.Accounts.OpenSignIn(id)
	if !ok || time.Since(since) < 30*time.Second {
		return spec, err
	}
	cs, lerr := s.M.Backend().List(ctx)
	if lerr != nil {
		return spec, err
	}
	for _, c := range cs {
		if c.Name == name {
			return spec, err // still running
		}
	}
	s.Accounts.LoginDone(ctx, id)
	return s.Accounts.LoginSpec(id)
}

// signIn runs the account's official sign-in command (`claude setup-token`,
// `codex login --device-auth`, `gh auth login`) in a throwaway container and
// bridges it to the browser. Nothing it prints is logged or kept: there is
// no history replay and the container is removed when the tab closes.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	id := r.PathValue("id")
	// Accept first, so a failure to start reaches the person as text in the
	// terminal instead of a bare "could not start".
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	fail := func(err error) {
		s.log("sign-in failed to start", "account", id, "err", err)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Write(ctx, websocket.MessageBinary, []byte("\r\n\x1b[31mBrine could not start the sign-in:\x1b[0m\r\n"+
			strings.ReplaceAll(err.Error(), "\n", "\r\n")+"\r\n\r\nRun `brine doctor` on the computer running Brine to check the container runtime.\r\n"))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"t":"exit","code":1,"start_failed":true}`))
		conn.Close(websocket.StatusNormalClosure, "")
	}
	if !s.imageReady(r.Context()) {
		// The UI words this one itself, in the person's language.
		s.log("sign-in failed to start", "account", id, "err", "session image missing", "image", s.Image)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		msg, _ := json.Marshal(map[string]any{"t": "exit", "code": 1, "start_failed": true, "reason": "image_missing", "image": s.Image})
		_ = conn.Write(ctx, websocket.MessageText, msg)
		conn.Close(websocket.StatusNormalClosure, "")
		return
	}
	spec, err := s.loginSpec(r.Context(), id)
	if err != nil {
		if errors.Is(err, accounts.ErrBusy) {
			err = errors.New("a sign-in for this account is already open (in another tab or device). Close it, or wait 30 seconds and try again")
		}
		fail(err)
		return
	}
	be := s.M.Backend()
	started := time.Now()
	finish := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = be.Remove(ctx, spec.Name)
		info := s.Accounts.LoginDone(ctx, id)
		s.log("sign-in closed", "account", id, "connected", info.Connected, "after", time.Since(started).Round(time.Second))
		s.publishAccounts(ctx)
		if accounts.IsGitHub(id) && info.Connected {
			go s.nameGitHub()
		}
	}
	bin, args, env, err := be.RunCommand(spec)
	if err != nil {
		finish()
		fail(err)
		return
	}
	cols, rows := term.ClampSize(intParam(r, "cols", 80), intParam(r, "rows", 24))
	catch := id == "claude" && !s.viaPublicTunnel(r)
	if catch {
		cols = max(cols, catchCols) // see catchCols: the token must not wrap
	}
	p, err := term.Start(bin, args, env, cols, rows)
	if err != nil {
		finish()
		fail(err)
		return
	}
	defer finish()
	by := IdentityFrom(r.Context()).Name
	s.log("sign-in opened", "account", id, "by", by)
	s.publishAccounts(r.Context())
	var t term.Terminal = p
	// `claude setup-token` ends by printing the token: save it here instead
	// of asking the person to copy it out of the terminal and paste it back.
	// Like a pasted token, never through the public tunnel.
	if catch {
		t = catchToken(p, func(tok string) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			info, err := s.Accounts.SetSecret(ctx, id, accounts.MethodToken, tok)
			if err != nil {
				s.log("sign-in token not saved", "account", id, "err", err)
				return
			}
			s.log("account connected", "account", info.ID, "method", info.Method, "by", by, "from", "sign-in")
			s.publishAccounts(ctx)
		})
	}
	bctx, cancel := LongLived(r)
	defer cancel()
	_ = term.Bridge(bctx, conn, t, nil)
}

// signInCommand gives `brine accounts connect` the command to run the
// sign-in in the user's own terminal. Only on this computer.
func (s *Server) signInCommand(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	if !fromSocket(r.Context()) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only from the brine command on this computer"})
		return
	}
	id := r.PathValue("id")
	spec, err := s.loginSpec(r.Context(), id)
	if err != nil {
		accountErr(w, err)
		return
	}
	bin, args, env, err := s.M.Backend().RunCommand(spec)
	if err != nil {
		s.Accounts.LoginDone(r.Context(), id)
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"bin": bin, "args": args, "env": env, "container": spec.Name})
}

// signInDone is called by `brine accounts connect` when its sign-in ended.
func (s *Server) signInDone(w http.ResponseWriter, r *http.Request) {
	if !s.accountsReady(w) {
		return
	}
	id := r.PathValue("id")
	var req struct {
		Container string `json:"container"`
	}
	_ = decode(r, &req)
	if strings.HasPrefix(req.Container, "brine-l-") {
		_ = s.M.Backend().Remove(r.Context(), req.Container)
	}
	info := s.Accounts.LoginDone(r.Context(), id)
	s.publishAccounts(r.Context())
	if accounts.IsGitHub(id) && info.Connected {
		go s.nameGitHub()
	}
	writeJSON(w, 200, info)
}
