package chip

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/chipvault"
	"github.com/LucasUltremare/brine/internal/saltbe"
)

// SettingEnabled is the "Use Chip" switch (off unless "true").
const SettingEnabled = "chip.enabled"

// Account is the Saltbe account Brine is signed in to.
type Account interface {
	Enabled() bool
	Profile(ctx context.Context) (saltbe.Profile, bool)
	Refresh(ctx context.Context) (saltbe.Profile, error)
	AccessToken(ctx context.Context) (string, error)
}

// Settings stores the switch.
type Settings interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

const (
	// refreshEvery: how often the account's products are read again.
	refreshEvery = 5 * time.Minute
	// checkEvery: how often Chip's health is asked for the status.
	checkEvery = 30 * time.Second
)

// Service decides when Brine uses Chip and holds the client. Safe for
// concurrent use; a nil Service is never available.
type Service struct {
	// Server is Chip's address (ServerOr); "off" or invalid: never offered.
	Server string
	// AccountPage is Saltbe's account page, shown when the account has no
	// Chip.
	AccountPage string
	Account     Account
	Settings    Settings
	Secrets     Secrets
	Log         interface {
		Info(msg string, args ...any)
		Warn(msg string, args ...any)
	}
	// VaultDir is where Brine keeps the account's notes, sealed, when it
	// is the vault ("" : never). See VaultWanted.
	VaultDir string
	// VaultClient is the vault's HTTP client (nil: chipvault's own). Tests.
	VaultClient *http.Client

	once   sync.Once
	client *Client

	mu          sync.Mutex
	health      Health
	healthAt    time.Time
	refreshedAt time.Time
	now         func() time.Time // tests

	vmu     sync.Mutex
	vrun    *chipvault.Runner
	vcancel context.CancelFunc
	vdone   chan struct{}
	vstop   string // "replaced", "cloud", "old-server" or "ended": why the vault stopped
	vstopAt time.Time
	wake    chan struct{}

	// What Chip said of the plan of an account that lost Chip (exportPlan).
	xmu   sync.Mutex
	xplan Plan
	xat   time.Time
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Available reports whether Chip can be offered: a valid server and a
// Saltbe account service.
func (s *Service) Available() bool {
	return s != nil && s.Server != "off" && ValidServer(s.Server) == nil && s.Account != nil && s.Account.Enabled()
}

// Wanted reports whether the person turned Chip on.
func (s *Service) Wanted(ctx context.Context) bool {
	if s == nil || s.Settings == nil {
		return false
	}
	v, _, _ := s.Settings.Setting(ctx, SettingEnabled)
	return v == "true"
}

// SetWanted turns Chip on or off. The projects' keys stay in the vault, so
// turning it on again reuses them (they can be revoked on Chip's Connect
// page).
func (s *Service) SetWanted(ctx context.Context, on bool) error {
	v := ""
	if on {
		v = "true"
	}
	if err := s.Settings.SetSetting(ctx, SettingEnabled, v); err != nil {
		return err
	}
	s.mu.Lock()
	s.healthAt = time.Time{}
	s.mu.Unlock()
	// Turning Chip off and on is how the notes come back here after
	// another computer took them over.
	s.vmu.Lock()
	s.vstop = ""
	s.vmu.Unlock()
	s.Wake()
	return nil
}

// Active reports whether Brine uses Chip now: available, turned on, and the
// signed-in account was granted the chip scope and has Chip. While active,
// Brine's own memory is not used for new sessions (its notes stay on disk).
func (s *Service) Active(ctx context.Context) bool {
	if !s.Available() || !s.Wanted(ctx) {
		return false
	}
	p, ok := s.Account.Profile(ctx)
	return ok && p.HasChip()
}

// exportPlan is the plan of an account that lost Chip while Chip was turned
// on: "export" (with its last day and where the notes are) while Chip still
// lets it export its notes, else the zero Plan. Chip is asked at most every
// refreshEvery. An account that has Chip, or Chip turned off, has none.
func (s *Service) exportPlan(ctx context.Context) Plan {
	if !s.Available() || !s.Wanted(ctx) {
		return Plan{}
	}
	p, ok := s.Account.Profile(ctx)
	if !ok || !p.HasScope(saltbe.ScopeChip) || p.HasChip() {
		return Plan{}
	}
	s.xmu.Lock()
	if s.xat.IsZero() || s.clock().Sub(s.xat) >= refreshEvery {
		s.xmu.Unlock()
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		pl, err := s.Client().Plan(cctx)
		cancel()
		s.xmu.Lock()
		switch {
		case err == nil:
			s.xplan = pl
		case errors.Is(err, ErrNoChip):
			s.xplan = Plan{}
		default:
			// Chip did not answer: what it said last still counts.
			if s.Log != nil {
				s.Log.Warn("chip: cannot read the account's plan", "err", err)
			}
		}
		s.xat = s.clock()
	}
	pl := s.xplan
	s.xmu.Unlock()
	if pl.State != "export" || !s.clock().Before(pl.Until) {
		return Plan{}
	}
	return pl
}

// forgetPlan makes the next exportPlan ask Chip again (or, with none, says
// the time to export is over).
func (s *Service) forgetPlan(over bool) {
	s.xmu.Lock()
	defer s.xmu.Unlock()
	if over {
		s.xplan, s.xat = Plan{}, s.clock()
		return
	}
	s.xat = time.Time{}
}

// Exporting reports whether the account lost Chip and may still export its
// notes: Brine keeps its vault connected (read only) and shows Chip's
// screens to export them, and nothing else. Sessions never use Chip then
// (Active is false).
func (s *Service) Exporting(ctx context.Context) bool {
	return s.exportPlan(ctx).State == "export"
}

// Client is the client of Chip's server.
func (s *Service) Client() *Client {
	s.once.Do(func() {
		s.client = &Client{Server: s.Server, Token: s.Account.AccessToken, Secrets: s.Secrets}
	})
	return s.client
}

// Status is what the settings page shows.
type Status struct {
	Available bool     `json:"available"`
	Enabled   bool     `json:"enabled"`
	SignedIn  bool     `json:"signed_in"`
	Scope     bool     `json:"scope"`
	Products  []string `json:"products"`
	HasChip   bool     `json:"has_chip"`
	Active    bool     `json:"active"`
	// URL is Chip's web UI; AccountPage is Saltbe's account page.
	URL         string  `json:"url,omitempty"`
	AccountPage string  `json:"account_page,omitempty"`
	Health      *Health `json:"health,omitempty"`
	// Vault is set when Brine keeps the account's notes on this computer.
	Vault *VaultStatus `json:"vault,omitempty"`
	// Export is set while the account lost Chip and may still export its
	// notes, until then.
	Export *ExportStatus `json:"export,omitempty"`
}

// ExportStatus: the account lost Chip; until Until its notes can be
// exported, in the Chip tab, and nothing else.
type ExportStatus struct {
	Until time.Time `json:"until"`
	// Notes is where they are: "vault" (on this computer) or "cloud".
	Notes string `json:"notes,omitempty"`
}

// OldServerRetry is how long a vault waits before trying a Chip server that
// was too old for it again.
var OldServerRetry = time.Hour

// VaultStatus is Brine as the vault: its state, never what it keeps.
type VaultStatus struct {
	// State is "connected", "connecting", "replaced" (another computer
	// took the notes over), "cloud" (the account keeps them in Chip's
	// cloud), "old-server" (Chip's server is older than this Brine's
	// vault: it tries again every OldServerRetry) or "ended" (the account
	// no longer has Chip and its time to export is over: the sealed notes
	// stay here).
	State    string    `json:"state"`
	LastSync time.Time `json:"last_sync,omitzero"`
	// Size is what the sealed notes take on disk, in bytes.
	Size  int64  `json:"size"`
	Error string `json:"error,omitempty"`
}

// Status reads the account's products again now and then, and, while Chip
// is on, asks Chip whether it answers and whether the notes can be reached.
func (s *Service) Status(ctx context.Context) Status {
	st := Status{Available: s.Available(), Products: []string{}}
	if !st.Available {
		return st
	}
	st.Enabled, st.URL, st.AccountPage = s.Wanted(ctx), s.Server+"/", s.AccountPage
	p, ok := s.Account.Profile(ctx)
	if !ok {
		return st
	}
	if st.Enabled && p.HasScope(saltbe.ScopeChip) {
		s.mu.Lock()
		due := s.clock().Sub(s.refreshedAt) >= refreshEvery
		if due {
			s.refreshedAt = s.clock()
		}
		s.mu.Unlock()
		if due {
			if np, err := s.Account.Refresh(ctx); err == nil {
				p = np
			} else if s.Log != nil {
				s.Log.Warn("chip: cannot read the account's products", "err", err)
			}
		}
	}
	st.SignedIn, st.Scope, st.HasChip = true, p.HasScope(saltbe.ScopeChip), p.HasChip()
	if p.Products != nil {
		st.Products = p.Products
	}
	st.Active = st.Enabled && st.HasChip
	if st.Active {
		h := s.check(ctx)
		st.Health = &h
	}
	if pl := s.exportPlan(ctx); pl.State == "export" {
		st.Export = &ExportStatus{Until: pl.Until, Notes: pl.Notes}
	}
	st.Vault = s.vaultStatus(ctx)
	return st
}

// check is Chip's health, asked at most every checkEvery.
func (s *Service) check(ctx context.Context) Health {
	s.mu.Lock()
	if !s.healthAt.IsZero() && s.clock().Sub(s.healthAt) < checkEvery {
		h := s.health
		s.mu.Unlock()
		return h
	}
	s.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	h := s.Client().Check(cctx)
	s.mu.Lock()
	s.health, s.healthAt = h, s.clock()
	s.mu.Unlock()
	return h
}

// Note what Chip said about the vault (from a tool or a note), so the
// status shows it without waiting for the next check.
func (s *Service) Note(err error) {
	if s == nil || err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case errors.Is(err, ErrVaultOffline):
		s.health, s.healthAt = Health{Reachable: true, Vault: "offline", Error: ErrVaultOffline.Error()}, s.clock()
	case errors.Is(err, ErrUnreachable):
		s.health, s.healthAt = Health{Vault: "unknown", Error: ErrUnreachable.Error()}, s.clock()
	case (errors.Is(err, ErrNoChip) || errors.Is(err, ErrExportOnly)) && s.Account != nil:
		// The account lost Chip: read its products again now, so Brine
		// stops using Chip (and says why) instead of failing on every call.
		s.refreshedAt = s.clock()
		go func() { _, _ = s.Account.Refresh(context.Background()) }()
	}
}

// Call runs one of Chip's tools for a project (Client.Call), and notes what
// Chip said about the vault.
func (s *Service) Call(ctx context.Context, p Project, cli, tool string, args json.RawMessage) (string, error) {
	out, err := s.Client().Call(ctx, p, cli, tool, args)
	s.Note(err)
	return out, err
}

// Raw calls Chip's API with the account (Client.Raw), and notes what Chip
// said about the vault.
func (s *Service) Raw(ctx context.Context, method, path string, body any) (string, error) {
	out, err := s.Client().Raw(ctx, method, path, body)
	s.Note(err)
	return out, err
}

// Ensure registers a project with Chip (Client.EnsureProject).
func (s *Service) Ensure(ctx context.Context, p Project) error {
	err := s.Client().EnsureProject(ctx, p)
	s.Note(err)
	return err
}

// VaultWanted reports whether Brine keeps the account's notes: Chip is
// active, and the account has Chip without Chip Cloud (whose notes are in
// Chip's cloud); or the account lost Chip and may still export them, and
// they are here (Chip then only reads them).
func (s *Service) VaultWanted(ctx context.Context) bool {
	if s == nil || s.VaultDir == "" {
		return false
	}
	if s.Active(ctx) {
		p, _ := s.Account.Profile(ctx)
		return slices.Contains(p.Products, "chip") && !slices.Contains(p.Products, "chip_cloud")
	}
	pl := s.exportPlan(ctx)
	return pl.State == "export" && pl.Notes == "vault"
}

// Wake makes RunVault look again now (Chip turned on or off, a new sign-in).
func (s *Service) Wake() {
	if s == nil {
		return
	}
	s.vmu.Lock()
	w := s.wake
	s.vmu.Unlock()
	if w != nil {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// RunVault keeps Brine as the vault while VaultWanted, looking again every
// interval and on Wake, until ctx ends. Brine only stores and returns the
// sealed blobs Chip's server hands it (internal/chipvault).
func (s *Service) RunVault(ctx context.Context, every time.Duration) {
	s.vmu.Lock()
	s.wake = make(chan struct{}, 1)
	w := s.wake
	s.vmu.Unlock()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.syncVault(ctx)
		select {
		case <-ctx.Done():
			s.stopVault()
			return
		case <-t.C:
		case <-w:
		}
	}
}

func (s *Service) syncVault(ctx context.Context) {
	want := s.VaultWanted(ctx)
	s.vmu.Lock()
	// Chip's server updates itself: a vault it was too old for tries again
	// after a while, not in a loop.
	if s.vstop == "old-server" && time.Since(s.vstopAt) > OldServerRetry {
		s.vstop = ""
	}
	// The account has Chip again: its notes come back.
	if s.vstop == "ended" && want && s.Active(ctx) {
		s.vstop = ""
	}
	running, stopped := s.vrun != nil, s.vstop != ""
	s.vmu.Unlock()
	switch {
	case want && !running && !stopped:
		if err := s.startVault(ctx); err != nil && s.Log != nil {
			s.Log.Warn("chip: cannot keep the notes on this computer", "err", err)
		}
	case !want && running:
		s.stopVault()
	}
}

func (s *Service) startVault(ctx context.Context) error {
	store, err := chipvault.OpenStore(s.VaultDir)
	if err != nil {
		return err
	}
	id, err := chipvault.LoadID(filepath.Join(s.VaultDir, "id"))
	if err != nil {
		return err
	}
	r := &chipvault.Runner{Server: s.Server, Store: store, VaultID: id, Token: s.Account.AccessToken, Client: s.VaultClient}
	vctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.vmu.Lock()
	s.vrun, s.vcancel, s.vdone = r, cancel, done
	s.vmu.Unlock()
	if s.Log != nil {
		s.Log.Info("chip: keeping the account's notes on this computer, sealed")
	}
	go func() {
		defer close(done)
		err := r.Run(vctx)
		s.vmu.Lock()
		if s.vrun == r {
			s.vrun, s.vcancel = nil, nil
			switch {
			case errors.Is(err, chipvault.ErrReplaced):
				s.vstop = "replaced"
			case errors.Is(err, chipvault.ErrCloud):
				s.vstop = "cloud"
			case errors.Is(err, chipvault.ErrOldServer):
				s.vstop = "old-server"
			case errors.Is(err, chipvault.ErrNoProduct):
				s.vstop = "ended"
				s.forgetPlan(true)
			}
			s.vstopAt = time.Now()
		}
		s.vmu.Unlock()
		if s.Log != nil && err != nil && !errors.Is(err, context.Canceled) {
			s.Log.Warn("chip: the vault stopped", "err", err)
		}
		cancel()
	}()
	return nil
}

func (s *Service) stopVault() {
	s.vmu.Lock()
	cancel, done := s.vcancel, s.vdone
	s.vrun, s.vcancel = nil, nil
	s.vmu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (s *Service) vaultStatus(ctx context.Context) *VaultStatus {
	if !s.VaultWanted(ctx) {
		return nil
	}
	s.vmu.Lock()
	r, stop := s.vrun, s.vstop
	s.vmu.Unlock()
	v := &VaultStatus{State: "connecting", Size: dirSize(s.VaultDir)}
	switch {
	case stop != "":
		v.State = stop
	case r != nil:
		st := r.State()
		v.LastSync, v.Error = st.LastSync, st.Error
		if st.Connected {
			v.State = "connected"
		}
	}
	return v
}

// dirSize is what the files under dir take, in bytes.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Embed asks Chip for a frame of its screens (Client.EmbedTicket), while
// Chip is active, or while the account may still export its notes.
func (s *Service) Embed(ctx context.Context) (Embed, error) {
	if !s.Active(ctx) && !s.Exporting(ctx) {
		return Embed{}, ErrOff
	}
	e, err := s.Client().EmbedTicket(ctx)
	s.Note(err)
	return e, err
}

// FrameOrigin is the origin Brine's page may frame for Chip ("" while Chip
// cannot be offered).
func (s *Service) FrameOrigin() string {
	if !s.Available() {
		return ""
	}
	return Origin(s.Server)
}
