package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/LucasUltremare/brine/internal/netx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/watch"
)

// Setting keys owned by the API.
const (
	keyTrashEnabled = "trash.enabled"
	keyTrashDays    = "trash.days"
	// DefaultTrashDays is how long the trash keeps a session.
	DefaultTrashDays = 30
)

// TrashSettings is Settings → Storage → Trash.
type TrashSettings struct {
	Enabled bool `json:"enabled"` // delete moves to the trash (default on)
	Days    int  `json:"days"`    // auto-empty after this many days; 0 = never
}

// Trash reads the trash settings with their defaults.
func (s *Server) Trash(ctx context.Context) TrashSettings {
	t := TrashSettings{Enabled: true, Days: DefaultTrashDays}
	st := s.M.Store()
	if v, ok, _ := st.Setting(ctx, keyTrashEnabled); ok {
		t.Enabled = v != "false"
	}
	if v, ok, _ := st.Setting(ctx, keyTrashDays); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			t.Days = n
		}
	}
	return t
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"trash":       s.Trash(r.Context()),
		"vault":       map[string]string{"where": s.VaultWhere},
		"max_active":  s.M.MaxActive(),
		"version":     s.Version,
		"runtime":     s.Info,
		"data_dir":    s.DataDir,
		"image":       s.imageStatus(r.Context()),
		"identity":    IdentityFrom(r.Context()),
		"pairing_ttl": int(PairingTTL / time.Second),
		"full_access": s.M.FullAccess(r.Context()),
		"host_setup":  s.M.HostSetup(r.Context()),
		"memory":      s.memorySettings(r.Context()),
		"watch":       s.watchSettings(r.Context()),
		// View-only devices may open session previews (off by default).
		"preview_viewers": PreviewViewers(r.Context(), s.M.Store()),
		"auto_update":     AutoUpdate(r.Context(), s.M.Store()),
	})
}

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Trash      *TrashSettings       `json:"trash"`
		FullAccess *bool                `json:"full_access"`
		HostSetup  *bool                `json:"host_setup"`
		Memory     *memorySettingsPatch `json:"memory"`
		Watch      *watch.Patch         `json:"watch"`
		// PreviewViewers: view-only devices may open session previews.
		PreviewViewers *bool `json:"preview_viewers"`
		// AutoUpdate: install a newer Brine on its own (see SettingAutoUpdate).
		AutoUpdate *bool `json:"auto_update"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if t := req.Trash; t != nil {
		if t.Days < 0 || t.Days > 3650 {
			writeErr(w, errors.Join(session.ErrBadRequest, errors.New("trash days must be 0 (never) to 3650")))
			return
		}
		st := s.M.Store()
		_ = st.SetSetting(r.Context(), keyTrashEnabled, strconv.FormatBool(t.Enabled))
		_ = st.SetSetting(r.Context(), keyTrashDays, strconv.Itoa(t.Days))
	}
	if v := req.FullAccess; v != nil {
		if err := s.M.Store().SetSetting(r.Context(), session.SettingFullAccess, strconv.FormatBool(*v)); err != nil {
			writeErr(w, err)
			return
		}
		if s.Orch != nil {
			s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "set_full_access", Detail: strconv.FormatBool(*v), Outcome: "ok"})
		}
	}
	// "Bring my CLI setup into sessions": new and restarted sessions get the
	// user's CLI instructions read-only (session/hostsetup.go).
	if v := req.HostSetup; v != nil {
		if err := s.M.Store().SetSetting(r.Context(), session.SettingHostSetup, strconv.FormatBool(*v)); err != nil {
			writeErr(w, err)
			return
		}
		if s.Orch != nil {
			s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "set_host_setup", Detail: strconv.FormatBool(*v), Outcome: "ok"})
		}
	}
	if v := req.PreviewViewers; v != nil {
		if err := s.M.Store().SetSetting(r.Context(), SettingPreviewViewers, strconv.FormatBool(*v)); err != nil {
			writeErr(w, err)
			return
		}
		if s.Orch != nil {
			s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "set_preview_viewers", Detail: strconv.FormatBool(*v), Outcome: "ok"})
		}
	}
	if v := req.AutoUpdate; v != nil {
		if err := s.M.Store().SetSetting(r.Context(), SettingAutoUpdate, strconv.FormatBool(*v)); err != nil {
			writeErr(w, err)
			return
		}
		if s.Orch != nil {
			s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "set_auto_update", Detail: strconv.FormatBool(*v), Outcome: "ok"})
		}
	}
	if req.Memory != nil {
		if err := s.setMemorySettings(r.Context(), who(r), req.Memory); err != nil {
			writeErr(w, err)
			return
		}
	}
	if req.Watch != nil {
		if err := s.setWatchSettings(r.Context(), who(r), req.Watch); err != nil {
			writeErr(w, err)
			return
		}
	}
	s.getSettings(w, r)
}

// EmptyOldTrash purges what has been in the trash longer than allowed.
func (s *Server) EmptyOldTrash(ctx context.Context) ([]string, error) {
	t := s.Trash(ctx)
	if t.Days == 0 {
		return nil, nil
	}
	gone, err := s.M.EmptyTrash(ctx, time.Now().Add(-time.Duration(t.Days)*24*time.Hour))
	if len(gone) > 0 {
		s.M.InvalidateUsage()
	}
	return gone, err
}

// ---------- network ----------

func (s *Server) netReady(w http.ResponseWriter) bool {
	if s.Net == nil {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("network options are not available")))
		return false
	}
	return true
}

func netErr(w http.ResponseWriter, err error) {
	if errors.Is(err, netx.ErrInput) {
		err = errors.Join(session.ErrBadRequest, err)
	}
	writeErr(w, err)
}

func (s *Server) getNetwork(w http.ResponseWriter, r *http.Request) {
	if s.netReady(w) {
		writeJSON(w, 200, s.Net.Status())
	}
}

func (s *Server) patchNetwork(w http.ResponseWriter, r *http.Request) {
	if !s.netReady(w) {
		return
	}
	var c netx.Change
	if err := decode(r, &c); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Net.Apply(r.Context(), c); err != nil {
		netErr(w, err)
		return
	}
	s.log("network settings changed", "by", IdentityFrom(r.Context()).Name)
	writeJSON(w, 200, s.Net.Status())
}

func (s *Server) tailscaleLogout(w http.ResponseWriter, r *http.Request) {
	if !s.netReady(w) {
		return
	}
	if err := s.Net.TailscaleLogout(r.Context()); err != nil {
		netErr(w, err)
		return
	}
	writeJSON(w, 200, s.Net.Status())
}

func (s *Server) cloudflareTest(w http.ResponseWriter, r *http.Request) {
	if !s.netReady(w) {
		return
	}
	instance := ""
	if s.Auth != nil {
		instance = s.Auth.Instance
	}
	res, err := s.Net.TestCloudflare(r.Context(), instance)
	if err != nil {
		netErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

// ---------- local-only ----------

type localKey struct{}

// MarkLocal tags requests that arrived on the owner-only Unix socket.
func MarkLocal(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), localKey{}, true)))
	})
}

func isLocal(r *http.Request) bool { v, _ := r.Context().Value(localKey{}).(bool); return v }

// attachCommand tells `brine attach` how to open a session in this terminal.
// Unix socket only: the web never needs it.
func (s *Server) attachCommand(w http.ResponseWriter, r *http.Request) {
	if !isLocal(r) {
		writeErr(w, errors.Join(session.ErrBadRequest, errors.New("only available to the brine CLI on this computer")))
		return
	}
	x, bin, args, env, err := s.M.AttachCommand(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"session": x.Name, "bin": bin, "args": args, "env": env})
}
