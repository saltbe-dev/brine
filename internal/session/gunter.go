package session

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/LucasUltremare/brine/internal/store"
)

// CreatedByGunter marks a fix session opened for Gunter (internal/gunter).
const CreatedByGunter = "gunter"

// GunterConfig gives coding sessions the MCP servers Gunter guards
// (internal/gunter): only while Gunter is on for the session's project, and
// only through Brine's MCP endpoint, with a token of the session's own.
// Gunter off: the session is as without Gunter. Gunter on but not
// reachable: the servers are not given, and Denied says so.
type GunterConfig struct {
	// Token returns a session's token for the guarded servers
	// (orch.Tokens.Gunter).
	Token func(sessionID string) string
	// Route is gunter.Manager.Route: the servers' names for a project, nil
	// when off, an error when Gunter is on but not reachable.
	Route func(ctx context.Context, projectID string) ([]string, error)
	// Denied is told about a session started without them (nil: nobody).
	Denied func(ctx context.Context, x store.Session, err error)
}

// SetGunter enables Gunter's servers in coding sessions.
func (m *Manager) SetGunter(c GunterConfig) { m.gunter = c }

// GunterLauncherProtocol is the launcher's protocol that takes the guarded
// servers on stdin; an older one would refuse the names, so its sessions
// start without them.
const GunterLauncherProtocol = 4

// gunterLaunch is what a coding session's CLI gets on stdin for Gunter's
// servers as it starts: its token and their names.
func (m *Manager) gunterLaunch(ctx context.Context, x store.Session) map[string]string {
	if m.gunter.Route == nil || m.gunter.Token == nil || !m.memoryReach(ctx, x) {
		return nil
	}
	names, err := m.gunter.Route(ctx, x.ProjectID)
	if err != nil {
		if m.gunter.Denied != nil {
			m.gunter.Denied(ctx, x, err)
		}
		return nil
	}
	if len(names) == 0 {
		return nil
	}
	if p, err := m.launcherProtocol(ctx, x.ContainerName); err != nil || p < GunterLauncherProtocol {
		if m.gunter.Denied != nil {
			m.gunter.Denied(ctx, x, errors.New("the session's image is older than Gunter's servers"))
		}
		return nil
	}
	names = slices.Clone(names)
	slices.Sort(names)
	return map[string]string{"BRINE_GUNTER_TOKEN": m.gunter.Token(x.ID), "BRINE_GUNTER_MCP": strings.Join(names, ",")}
}

// GunterSession is the coding session a Gunter token may be used by: a live
// one, not Brine's machine.
func (m *Manager) GunterSession(ctx context.Context, id string) (store.Session, bool) {
	x, err := m.st.Session(ctx, id)
	if err != nil || x.Status != store.StatusRunning || m.IsAgent(ctx, x) {
		return store.Session{}, false
	}
	return x, true
}
