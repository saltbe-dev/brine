// Package api serves Brine's control API. In Phase 1 it listens only on a
// Unix socket that only the owner can open (0600 in an 0700 directory); the
// network listener with device auth arrives in Phases 2 and 3.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/LucasUltremare/brine/internal/projfiles"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/accounts"
	"github.com/LucasUltremare/brine/internal/chat"
	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/gunter"
	"github.com/LucasUltremare/brine/internal/hwinfo"
	"github.com/LucasUltremare/brine/internal/localai"
	"github.com/LucasUltremare/brine/internal/mcpauth"
	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/netx"
	"github.com/LucasUltremare/brine/internal/notify"
	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
	"github.com/LucasUltremare/brine/internal/update"
	"github.com/LucasUltremare/brine/internal/vicent"
	"github.com/LucasUltremare/brine/internal/watch"
)

// Server is the HTTP API.
type Server struct {
	M       *session.Manager
	Hub     *events.Hub
	Info    env.Info
	Version string
	Update  *update.Service
	Image   string
	Listen  string // network listener address, for `brine ui`
	Log     *slog.Logger
	// Auth issues pairing codes and revokes devices (nil: pairing disabled).
	Auth *Auth
	// Addresses lists where other devices can reach Brine, best first.
	Addresses func() []Address
	// Net runs LAN, Tailscale and Cloudflare access (nil: not available).
	Net *netx.Manager
	// VaultWhere says where the vault's master key lives.
	VaultWhere string
	DataDir    string
	// Accounts connects the CLIs and GitHub (nil: not available).
	Accounts *accounts.Manager
	// Orch is the orchestrator (approvals, audit, publish); Tokens its MCP
	// tokens; MCPURL the MCP endpoint on this computer ("" when off).
	Orch   *orch.Orchestrator
	Tokens *orch.Tokens
	MCPURL string
	// Push sends Web Push notifications (nil: not available).
	Push *notify.Service
	// Saltbe is the optional hosted account, reached only over HTTP. Nil or
	// not enabled: everything stays local.
	Saltbe CloudAccount
	// Chat is Brine's chat (nil: not available).
	Chat *chat.Service
	// GitHub lists and clones the signed-in user's repositories (nil: not available).
	GitHub *orch.GitHubRepos
	// Tasks runs tasks: queue, review, approve (nil: not available).
	Tasks *tasks.Scheduler
	// Memory is Brine's memory (nil or off: its routes answer 404).
	Memory *memory.Switch
	// Files is the project's Files screen (nil: not available).
	Files *projfiles.Service
	// Chip is used instead of Memory when turned on (nil: never offered).
	Chip *chip.Service
	// Watch follows each project's remote (nil: not available).
	Watch *watch.Watcher
	// Hardware describes this computer for local AI (nil: not available).
	Hardware *hwinfo.Detector
	// LocalAI manages local models through Ollama (beta; nil: not available).
	LocalAI *localai.Service
	// Remote connects CLIs on other computers over OAuth (nil: --mcp-listen off).
	Remote *mcpauth.Server
	// Preview shows a session's web server (nil: not available).
	Preview *preview.Service
	// Vicent runs the Vicent tab (nil: not available).
	Vicent *vicent.Manager
	// Bridge carries a session's site to Vicent and back (nil: not available).
	Bridge *vicent.Bridge
	// Gunter runs the Gunter tab (nil: not available); GunterHooks are its
	// fix sessions, memory and audit.
	Gunter      *gunter.Manager
	GunterHooks gunter.Hooks

	viewers viewers
	probe   imageProbe
}

func (s *Server) log(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Info(msg, args...)
	}
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	sessionImage.Store(s.Image)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/projects", s.listProjects)
	mux.HandleFunc("POST /api/v1/projects", s.addProject)
	mux.HandleFunc("GET /api/v1/github/repos", s.listGitHubRepos)
	mux.HandleFunc("POST /api/v1/github/repos", s.createGitHubRepo)
	mux.HandleFunc("GET /api/v1/github/owners", s.listGitHubOwners)
	mux.HandleFunc("POST /api/v1/github/clone", s.cloneGitHubRepo)
	mux.HandleFunc("PUT /api/v1/github/default", s.putGitHubDefault)
	mux.HandleFunc("PUT /api/v1/projects/{id}/github", s.putProjectGitHub)
	mux.HandleFunc("GET /api/v1/sessions", s.listSessions)
	mux.HandleFunc("POST /api/v1/sessions", s.createSession)
	mux.HandleFunc("GET /api/v1/sessions/{id}", s.getSession)
	mux.HandleFunc("GET /api/v1/sessions/{id}/screen", s.screen)
	mux.HandleFunc("POST /api/v1/sessions/{id}/restore", s.auditedFunc("restore_session", s.sessionTarget, s.restoreSession))
	mux.HandleFunc("PUT /api/v1/sessions/{id}/folder", s.moveSession)
	mux.HandleFunc("POST /api/v1/sessions/{id}/{action}", s.sessionAction)
	mux.HandleFunc("GET /api/v1/trash", s.listTrash)
	mux.HandleFunc("DELETE /api/v1/trash", s.auditedFunc("empty_trash", nil, s.emptyTrash))
	mux.HandleFunc("GET /api/v1/storage", s.storage)
	mux.HandleFunc("DELETE /api/v1/spares", s.dropSpares)
	mux.HandleFunc("GET /api/v1/folders", s.listFolders)
	mux.HandleFunc("POST /api/v1/folders", s.addFolder)
	mux.HandleFunc("PATCH /api/v1/folders/{id}", s.updateFolder)
	mux.HandleFunc("DELETE /api/v1/folders/{id}", s.auditedFunc("delete_folder", pathID, s.deleteFolder))
	mux.HandleFunc("PUT /api/v1/projects/{id}/folder", s.moveProject)
	mux.HandleFunc("PATCH /api/v1/projects/{id}", s.renameProject)
	mux.HandleFunc("DELETE /api/v1/projects/{id}", s.removeProject)
	mux.HandleFunc("POST /api/v1/projects/{id}/update", s.updateProject)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}", s.auditedFunc("delete_session", s.sessionTarget, s.deleteSession, "mode", "purge"))
	mux.HandleFunc("GET /api/v1/sessions/{id}/term", s.terminal)
	mux.HandleFunc("POST /api/v1/sessions/{id}/files", s.addSessionFile)
	mux.HandleFunc("GET /api/v1/sessions/{id}/shells", s.listShells)
	mux.HandleFunc("GET /api/v1/sessions/{id}/preview", s.getPreview)
	mux.HandleFunc("POST /api/v1/sessions/{id}/preview", s.openPreview)
	mux.HandleFunc("POST /api/v1/sessions/{id}/shells", s.openShell)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}/shells/{shell}", s.closeShell)
	mux.HandleFunc("GET /api/v1/events", s.eventsWS)
	mux.HandleFunc("GET /api/v1/auth/check", s.whoami)
	mux.HandleFunc("POST /api/v1/auth/logout", s.signOut)
	mux.HandleFunc("POST /api/v1/pair/code", s.pairCode)
	mux.HandleFunc("GET /api/v1/devices", s.listDevices)
	mux.HandleFunc("PATCH /api/v1/devices/{id}", s.setDeviceRole)
	mux.HandleFunc("DELETE /api/v1/devices/{id}", s.auditedFunc("revoke_device", pathID, s.revokeDevice))
	mux.HandleFunc("GET /api/v1/update", s.getUpdate)
	mux.HandleFunc("POST /api/v1/update/check", s.checkUpdate)
	mux.HandleFunc("POST /api/v1/update", s.auditedFunc("update_brine", nil, s.applyUpdate))
	mux.HandleFunc("GET /api/v1/settings", s.getSettings)
	mux.HandleFunc("PATCH /api/v1/settings", s.patchSettings)
	mux.HandleFunc("GET /api/v1/network", s.getNetwork)
	mux.HandleFunc("PATCH /api/v1/network", s.auditedFunc("change_network", nil, s.patchNetwork))
	mux.HandleFunc("POST /api/v1/network/tailscale/logout", s.auditedFunc("tailscale_logout", nil, s.tailscaleLogout))
	mux.HandleFunc("POST /api/v1/network/cloudflare/test", s.cloudflareTest)
	mux.HandleFunc("GET /api/v1/sessions/{id}/attach", s.attachCommand)
	mux.HandleFunc("GET /api/v1/accounts", s.listAccounts)
	mux.HandleFunc("PUT /api/v1/accounts/{id}", s.auditedFunc("set_account", pathID, s.putAccount))
	mux.HandleFunc("DELETE /api/v1/accounts/{id}", s.auditedFunc("remove_account", pathID, s.deleteAccount))
	mux.HandleFunc("PUT /api/v1/accounts/{id}/model", s.auditedFunc("set_account_model", pathID, s.putAccountModel))
	mux.HandleFunc("GET /api/v1/accounts/{id}/sign-in", s.signIn)
	mux.HandleFunc("POST /api/v1/accounts/{id}/sign-in/command", s.signInCommand)
	mux.HandleFunc("POST /api/v1/accounts/{id}/sign-in/done", s.signInDone)
	mux.HandleFunc("GET /api/v1/agent", s.getAgent)
	mux.HandleFunc("PUT /api/v1/agent", s.putAgent)
	mux.HandleFunc("POST /api/v1/agent/ask", s.askBrine)
	mux.HandleFunc("GET /api/v1/chat", s.getChat)
	mux.HandleFunc("POST /api/v1/chat", s.postChat)
	mux.HandleFunc("POST /api/v1/chat/files", s.addChatFile)
	mux.HandleFunc("POST /api/v1/chat/machine", s.chatMachine)
	mux.HandleFunc("GET /api/v1/chat/{id}", s.getChatThread)
	mux.HandleFunc("GET /api/v1/chat/{id}/live", s.chatLive)
	mux.HandleFunc("POST /api/v1/chat/{id}/stop", s.stopChat)
	mux.HandleFunc("POST /api/v1/chat/{id}/continue", s.continueChat)
	mux.HandleFunc("DELETE /api/v1/chat/{id}", s.deleteChat)
	mux.HandleFunc("PUT /api/v1/projects/{id}/default-push", s.putDefaultPush)
	mux.HandleFunc("PUT /api/v1/projects/{id}/agent-rule", s.putProjectRule)
	mux.HandleFunc("GET /api/v1/approvals", s.listApprovals)
	mux.HandleFunc("POST /api/v1/approvals/{id}", s.decideApproval)
	mux.HandleFunc("GET /api/v1/audit", s.listAudit)
	mux.HandleFunc("POST /api/v1/audit/{id}/undo", s.undoAnswer)
	mux.HandleFunc("GET /api/v1/agent/digest", s.getDigest)
	mux.HandleFunc("GET /api/v1/plan", s.getPlan)
	mux.HandleFunc("PUT /api/v1/plan", s.putPlan)
	mux.HandleFunc("DELETE /api/v1/plan", s.deletePlan)
	mux.HandleFunc("PATCH /api/v1/plan/steps/{n}", s.patchStep)
	mux.HandleFunc("POST /api/v1/sessions/{id}/takeover", s.takeOver)
	mux.HandleFunc("POST /api/v1/sessions/{id}/answer", s.answerSession)
	mux.HandleFunc("POST /api/v1/sessions/{id}/input", s.auditedFunc("send_input", s.sessionTarget, s.sendInput))
	mux.HandleFunc("GET /api/v1/sessions/{id}/changes", s.sessionChanges)
	mux.HandleFunc("POST /api/v1/sessions/{id}/publish", s.publish)
	mux.HandleFunc("GET /api/v1/sessions/{id}/pr", s.sessionPR)
	mux.HandleFunc("POST /api/v1/sessions/{id}/pr", s.openPR)
	mux.HandleFunc("GET /api/v1/mcp/token", s.mcpToken)
	s.memoryRoutes(mux)
	s.filesRoutes(mux)
	s.chipRoutes(mux)
	s.watchRoutes(mux)
	s.hardwareRoutes(mux)
	s.localAIRoutes(mux)
	s.remoteRoutes(mux)
	s.vicentRoutes(mux)
	s.bridgeRoutes(mux)
	s.gunterRoutes(mux)
	mux.HandleFunc("POST /api/v1/mcp/token", s.mcpToken)
	mux.HandleFunc("GET /api/v1/push/key", s.pushKey)
	mux.HandleFunc("POST /api/v1/push/subscribe", s.pushSubscribe)
	mux.HandleFunc("PUT /api/v1/push/mutes", s.pushMutes)
	mux.HandleFunc("POST /api/v1/push/unsubscribe", s.pushUnsubscribe)
	mux.HandleFunc("POST /api/v1/push/test", s.pushTest)
	mux.HandleFunc("GET /api/v1/tasks", s.listTasks)
	mux.HandleFunc("POST /api/v1/tasks", s.createTask)
	mux.HandleFunc("GET /api/v1/tasks/{id}", s.getTask)
	mux.HandleFunc("GET /api/v1/tasks/{id}/diff", s.taskDiff)
	mux.HandleFunc("POST /api/v1/tasks/{id}/approve", s.approveTask)
	mux.HandleFunc("POST /api/v1/tasks/{id}/changes", s.askTaskChanges)
	mux.HandleFunc("POST /api/v1/tasks/{id}/discard", s.discardTask)
	mux.HandleFunc("PUT /api/v1/projects/{id}/task-push", s.putTaskPush)
	mux.HandleFunc("GET /api/v1/projects/{id}/publish", s.getProjectPublish)
	mux.HandleFunc("GET /api/v1/saltbe", s.getSaltbe)
	mux.HandleFunc("POST /api/v1/saltbe/sign-in", s.saltbeSignIn)
	mux.HandleFunc("DELETE /api/v1/saltbe/sign-in", s.saltbeCancel)
	mux.HandleFunc("POST /api/v1/saltbe/sign-out", s.saltbeSignOut)
	return limitBody(mux)
}

func limitBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(64 << 10)
		if isUpload(r) {
			limit = session.MaxFile
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, session.ErrBadRequest):
		code = http.StatusBadRequest
	case errors.Is(err, store.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, session.ErrConflict), errors.Is(err, store.ErrIllegalTransition):
		code = http.StatusConflict
	case errors.Is(err, session.ErrLimit):
		code = http.StatusTooManyRequests
	}
	if code == http.StatusInternalServerError && isMissingImage(err.Error()) {
		img, _ := sessionImage.Load().(string)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "The session image " + img + " isn't ready. Run `brine doctor` on the computer running Brine.",
			"code":  imageCode, "image": img,
		})
		return
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.Join(session.ErrBadRequest, err)
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	var seq uint64
	if s.Hub != nil {
		seq = s.Hub.Seq()
	}
	writeJSON(w, 200, map[string]any{"ok": true, "version": s.Version, "runtime": s.Info, "image": s.Image, "image_ready": s.imageReady(r.Context()), "listen": s.Listen, "seq": seq})
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.M.Projects(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	if ps == nil {
		ps = []store.Project{}
	}
	writeJSON(w, 200, ps)
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	p, err := s.M.AddProject(r.Context(), req.Path, req.Name)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.auditUser(r.Context(), who(r), "add_project", p.Name, p.HostPath, "ok")
	writeJSON(w, 201, p)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	vs, err := s.M.List(r.Context(), r.URL.Query().Get("stats") == "1")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, vs)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req session.CreateRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	req.CreatedBy = "user"
	// A client disconnecting must not leave a half-built session behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	x, tm, err := s.M.Create(ctx, req)
	outcome := "ok"
	if err != nil {
		outcome = "failed: " + err.Error()
	}
	detail := req.Project + " · " + req.CLI
	if req.Model != "" {
		detail += " · " + req.Model
	}
	s.auditUser(ctx, who(r), "create_session", x.Name, detail, outcome)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"session": x, "timings": tm})
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	x, err := s.M.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	// ?lines=N: more scrollback, for the terminal's search (at most
	// session.MaxOutputLines).
	text, err := s.M.Output(r.Context(), r.PathValue("id"), intParam(r, "lines", 200))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"text": text})
}

// sessionAction is action, audited as session_<action>.
func (s *Server) sessionAction(w http.ResponseWriter, r *http.Request) {
	s.auditedFunc("session_"+r.PathValue("action"), s.sessionTarget, s.action)(w, r)
}

func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	// Leaving the page must not stop it halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	x, err := s.M.Do(ctx, r.PathValue("id"), session.Action(r.PathValue("action")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	// The caller must say what happens to the workspace: mode=trash (default
	// in the UI; restorable), keep (left on disk) or purge (deleted, with any
	// uncommitted work). purge=true|false is the Phase 2 spelling.
	q := r.URL.Query()
	mode := session.DeleteMode(q.Get("mode"))
	switch q.Get("purge") {
	case "true":
		mode = session.DeletePurge
	case "false":
		mode = session.DeleteKeep
	}
	if mode == "" {
		writeErr(w, errors.Join(session.ErrBadRequest, errors.New("pass mode=trash, mode=keep or mode=purge")))
		return
	}
	if err := s.M.Delete(r.Context(), r.PathValue("id"), mode); err != nil {
		writeErr(w, err)
		return
	}
	s.M.InvalidateUsage()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) restoreSession(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	x, err := s.M.Restore(ctx, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

func (s *Server) listTrash(w http.ResponseWriter, r *http.Request) {
	vs, err := s.M.Trash(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, vs)
}

func (s *Server) emptyTrash(w http.ResponseWriter, r *http.Request) {
	gone, err := s.M.EmptyTrash(r.Context(), time.Time{})
	s.M.InvalidateUsage()
	if err != nil {
		writeErr(w, err)
		return
	}
	if gone == nil {
		gone = []string{}
	}
	writeJSON(w, 200, map[string]any{"purged": gone})
}

// dropSpares: DELETE /api/v1/spares frees the pre-warmed clones.
func (s *Server) dropSpares(w http.ResponseWriter, r *http.Request) {
	n := s.M.DropSpares()
	s.M.InvalidateUsage()
	if s.Orch != nil {
		s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "drop_spares", Detail: strconv.Itoa(n), Outcome: "ok"})
	}
	writeJSON(w, 200, map[string]int{"dropped": n})
}

func (s *Server) storage(w http.ResponseWriter, r *http.Request) {
	u, err := s.M.DiskUsage(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) listFolders(w http.ResponseWriter, r *http.Request) {
	fs, err := s.M.Folders(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, fs)
}

func (s *Server) addFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		ParentID string `json:"parent_id"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	f, err := s.M.AddFolder(r.Context(), req.Name, req.ParentID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, f)
}

func (s *Server) updateFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Position int    `json:"position"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.M.UpdateFolder(r.Context(), r.PathValue("id"), req.Name, req.Position); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) {
	if err := s.M.DeleteFolder(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type moveReq struct {
	FolderID string `json:"folder_id"`
}

func (s *Server) moveProject(w http.ResponseWriter, r *http.Request) {
	var req moveReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	p, err := s.M.MoveProject(r.Context(), r.PathValue("id"), req.FolderID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) moveSession(w http.ResponseWriter, r *http.Request) {
	var req moveReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.M.MoveSession(r.Context(), r.PathValue("id"), req.FolderID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

// ListenUnix opens the control socket with owner-only permissions. A stale
// socket file from a crashed daemon is replaced; a live one is an error.
func ListenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, errors.New("another brine daemon is already running on " + path)
	}
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		if strings.Contains(err.Error(), "too long") || strings.Contains(err.Error(), "invalid argument") {
			return nil, errors.New("socket path too long, set BRINE_DATA_DIR to a shorter path: " + path)
		}
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
