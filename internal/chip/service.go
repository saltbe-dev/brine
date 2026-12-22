package chip

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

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

	once   sync.Once
	client *Client

	mu          sync.Mutex
	health      Health
	healthAt    time.Time
	refreshedAt time.Time
	now         func() time.Time // tests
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
	case errors.Is(err, ErrNoChip) && s.Account != nil:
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
