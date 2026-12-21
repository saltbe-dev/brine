// Package env manages the isolated environments (containers) that Brine
// sessions run in. The EnvBackend interface hides the runtime; the OCI
// implementation covers Podman and Docker-compatible CLIs (Docker, Colima,
// OrbStack) with one argument set.
//
// Hardening rules are strict by default and loosened only where Brine
// needs it: a session's own clone and home are bind mounted, plus, only when
// the user opts in, a fixed list of their own CLI instructions (SetupItems),
// read-only. Nothing else from the host is ever mounted.
package env

import (
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/execx"
)

const (
	// LabelKey marks every container Brine creates. Brine only ever lists,
	// changes or removes containers that carry it.
	LabelKey = "dev.saltbe.brine"
	// LabelSession carries the session id.
	LabelSession = "dev.saltbe.brine.session"
	// LabelProject carries the project id.
	LabelProject = "dev.saltbe.brine.project"
	// LabelInstance identifies the daemon (data dir) that owns the container,
	// so two Brine instances sharing one runtime never touch each other's.
	LabelInstance = "dev.saltbe.brine.instance"

	// ContainerUser is the unprivileged user inside every container.
	ContainerUser = "1000:1000"
	// Workdir is where the session's clone is mounted.
	Workdir = "/workspace"
	// HomeDir is the container user's home (bind mounted per session).
	HomeDir = "/home/brine"
)

// Session containers are "brine-s-<12 hex>"; throwaway sign-in containers
// (Settings → Accounts) are "brine-l-<12 hex>"; an app Brine runs for the
// person (Vicent) is "brine-a-<12 hex>".
var nameRe = regexp.MustCompile(`^brine-[sla]-[0-9a-f]{12}$`)

// ValidName reports whether name is a container name Brine generates.
// Callers never act on a container whose name fails this check.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// ContainerName maps a session id ("s-<12 hex>") to its container name.
func ContainerName(sessionID string) string { return "brine-" + sessionID }

// LabelApp marks an app's container with the app's name ("vicent"). It is
// no session: Reconcile leaves it to the app's own manager.
const LabelApp = "dev.saltbe.brine.app"

// IsAppName reports whether name is an app's container.
func IsAppName(name string) bool { return ValidName(name) && strings.HasPrefix(name, "brine-a-") }

// LabelLogin marks a throwaway sign-in container with its account.
const LabelLogin = "dev.saltbe.brine.login"

// Mount is a bind mount from the host into the container.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
	// Setup marks an item of the user's own CLI setup (SetupItems). Validate
	// holds such a mount to that list: read-only, same path under the home.
	Setup bool
}

// SetupItems are the only parts of the user's own CLI setup a session may
// get ("Bring my CLI setup into sessions", off by default), as paths under
// the home folder, per CLI. Instructions, agents, commands and skills only:
// never credentials (.credentials.json, auth.json), settings files or a
// CLI's whole folder. Items ending in ".md" are files, the others folders.
var SetupItems = map[string][]string{
	"claude": {".claude/CLAUDE.md", ".claude/agents", ".claude/commands", ".claude/skills"},
	// Local sessions run Claude Code (local AI, beta).
	"local":  {".claude/CLAUDE.md", ".claude/agents", ".claude/commands", ".claude/skills"},
	"codex":  {".codex/AGENTS.md", ".codex/prompts"},
	"gemini": {".gemini/GEMINI.md", ".gemini/commands"},
}

// isSetupItem reports whether rel is one of SetupItems.
func isSetupItem(rel string) bool {
	for _, items := range SetupItems {
		for _, it := range items {
			if it == rel {
				return true
			}
		}
	}
	return false
}

// credentialNames are names no mount may ever have as its source: CLI
// sign-ins and settings files, which hold secrets or point at them.
var credentialNames = map[string]bool{
	".credentials.json": true, ".claude.json": true, "settings.json": true, "settings.local.json": true,
	"auth.json": true, "config.toml": true, "hosts.yml": true, "oauth_creds.json": true,
	"google_accounts.json": true, ".env": true,
}

// Limits caps a container's resources.
type Limits struct {
	CPUs     float64
	MemoryMB int
	PIDs     int
}

// DefaultLimits are applied unless the session asks for others.
var DefaultLimits = Limits{CPUs: 2, MemoryMB: 4096, PIDs: 1024}

// Spec describes a container to create.
type Spec struct {
	Name     string
	Image    string
	Hostname string
	Labels   map[string]string
	Mounts   []Mount
	Env      map[string]string // non-secret only; secrets never go through argv
	Limits   Limits
	Cmd      []string
	// HomeTmpfs puts the home directory in memory (sign-in containers), so
	// nothing the CLI writes there outlives the container.
	HomeTmpfs bool
	// HostGateway adds host.docker.internal for the machine running Brine
	// (the Brine agent reaches the daemon's MCP endpoint through it).
	HostGateway bool
	// HostLoopback lets the container reach the host's loopback at
	// HostLoopbackAddr (rootless Podman with slirp4netns). Only the Brine
	// agent's machine gets it: the daemon's MCP endpoint listens on loopback.
	HostLoopback bool
	// HostSocket is a folder of this computer holding the daemon's Unix
	// socket, mounted read-only at SocketDir (rootless Podman on Linux).
	// brine-launch relays SocketURL to it, so the container reaches Brine's
	// endpoint and nothing else on the host's loopback.
	HostSocket string
}

// HostGatewayName is how a container with HostGateway names the host.
const HostGatewayName = "host.docker.internal"

// HostLoopbackAddr is the host's loopback as a HostLoopback container sees it.
const HostLoopbackAddr = "10.0.2.2"

// A container with HostSocket. Must match cmd/brine-launch/relay.go.
const (
	SocketDir  = "/run/brine"
	SocketName = "brine.sock"
	// SocketURL is where brine-launch listens, inside the container only.
	SocketURL = "http://127.0.0.1:7434"
)

// Launch is what a CLI receives when it starts. Secrets travel only on
// brine-launch's stdin.
type Launch struct {
	Secrets  map[string]string
	AuthMode string // none, subscription, api_key
}

// Container is one Brine container as the runtime reports it.
type Container struct {
	Name      string
	State     string // running, paused, exited, created, ...
	SessionID string
	Instance  string
}

// Stats is a resource snapshot.
type Stats struct {
	CPUPercent float64
	MemBytes   uint64
	MemLimit   uint64
}

// Info describes the detected runtime.
type Info struct {
	Backend  string // podman | docker
	Flavor   string // podman, docker, colima, orbstack, docker-desktop
	Version  string
	Rootless bool
	// Remote: Podman only forwards to a service elsewhere (Podman Desktop's
	// machine, `podman system connection`), which cannot see this computer's
	// folders, so nothing Brine mounts reaches the containers.
	Remote bool
}

// ExecOpts tunes one exec into a container.
type ExecOpts struct {
	Stdin   io.Reader
	Timeout time.Duration
	Workdir string
	// MaxBytes caps each output stream (0: 1 MiB).
	MaxBytes int
}

// Backend is the isolation runtime.
type Backend interface {
	Name() string
	Detect(ctx context.Context) (Info, error)
	Create(ctx context.Context, s Spec) error
	Exec(ctx context.Context, name string, argv []string, o ExecOpts) (execx.Result, error)
	Pause(ctx context.Context, name string) error
	Unpause(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
	List(ctx context.Context) ([]Container, error)
	Stats(ctx context.Context, names []string) (map[string]Stats, error)
	ImagePresent(ctx context.Context, ref string) (bool, error)
	// AttachCommand is the command that, run on a PTY, attaches an
	// interactive client to the session's tmux.
	AttachCommand(name string) (bin string, args []string, env []string, err error)
	// RunCommand is the command that, run on a PTY, starts a new container
	// for s in the foreground (removed when its process exits).
	RunCommand(s Spec) (bin string, args []string, env []string, err error)
}

var envNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// forbiddenEnv are names that must never be set through container argv:
// credentials (they travel by stdin, see brine-launch) and variables that
// change how the system behaves.
var forbiddenEnv = regexp.MustCompile(`^(PATH|HOME|USER|SHELL|LD_.*|DYLD_.*|.*TOKEN.*|.*SECRET.*|.*PASSWORD.*|.*_KEY|.*API_KEY.*|ANTHROPIC_.*|OPENAI_.*|GEMINI_.*|GOOGLE_.*|DOCKER_.*|CONTAINER_.*)$`)

// allowedEnv are plain settings that forbiddenEnv's prefixes would otherwise
// catch. Each one is named, never a pattern: ANTHROPIC_BASE_URL, for one,
// would send the CLI's traffic somewhere else.
var allowedEnv = map[string]bool{
	"ANTHROPIC_MODEL": true, // the model Claude Code starts with (accounts.CLIEnv)
}

// Validate checks a spec against the hardening rules before any runtime call.
func (s Spec) Validate() error {
	if !ValidName(s.Name) {
		return fmt.Errorf("invalid container name %q", s.Name)
	}
	if s.Image == "" || strings.ContainsAny(s.Image, " \t\n") {
		return fmt.Errorf("invalid image %q", s.Image)
	}
	for _, m := range s.Mounts {
		if !strings.HasPrefix(m.Source, "/") || !strings.HasPrefix(m.Target, "/") {
			return fmt.Errorf("mount paths must be absolute: %q -> %q", m.Source, m.Target)
		}
		// --mount uses commas as separators; refuse instead of escaping.
		if strings.ContainsAny(m.Source+m.Target, ",\n\x00") {
			return fmt.Errorf("mount path contains a forbidden character: %q", m.Source)
		}
		for _, bad := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman", "/run/user"} {
			if strings.HasPrefix(m.Source, bad) {
				return fmt.Errorf("refusing to mount a runtime socket: %q", m.Source)
			}
		}
		if m.Source == "/" || m.Target == "/" {
			return fmt.Errorf("refusing to mount the root filesystem")
		}
		if credentialNames[path.Base(m.Source)] {
			return fmt.Errorf("refusing to mount a credentials or settings file: %q", m.Source)
		}
		if m.Setup {
			rel, ok := strings.CutPrefix(m.Target, HomeDir+"/")
			switch {
			case !m.ReadOnly:
				return fmt.Errorf("CLI setup must be mounted read-only: %q", m.Target)
			case !ok || !isSetupItem(rel):
				return fmt.Errorf("not a CLI setup item: %q", m.Target)
			case path.Clean(m.Source) != m.Source || !strings.HasSuffix(m.Source, "/"+rel):
				return fmt.Errorf("CLI setup source %q does not match %q", m.Source, m.Target)
			}
		}
	}
	if s.HostSocket != "" && (!strings.HasPrefix(s.HostSocket, "/") || s.HostSocket == "/" || strings.ContainsAny(s.HostSocket, ",\n\x00")) {
		return fmt.Errorf("invalid socket folder %q", s.HostSocket)
	}
	for k := range s.Env {
		if !envNameRe.MatchString(k) || (forbiddenEnv.MatchString(k) && !allowedEnv[k]) {
			return fmt.Errorf("environment variable %q is not allowed in a container spec", k)
		}
	}
	if s.Limits.CPUs <= 0 || s.Limits.MemoryMB < 256 || s.Limits.PIDs < 64 {
		return fmt.Errorf("limits too low or missing: %+v", s.Limits)
	}
	return nil
}
