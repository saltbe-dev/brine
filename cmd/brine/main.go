// brine is both the daemon (`brine up`) and its command-line client.
package main

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/LucasUltremare/brine/internal/projfiles"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/LucasUltremare/brine/internal/accounts"
	"github.com/LucasUltremare/brine/internal/api"
	"github.com/LucasUltremare/brine/internal/chat"
	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/gunter"
	"github.com/LucasUltremare/brine/internal/hwinfo"
	"github.com/LucasUltremare/brine/internal/llmproxy"
	"github.com/LucasUltremare/brine/internal/localai"
	"github.com/LucasUltremare/brine/internal/mcpauth"
	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/netx"
	"github.com/LucasUltremare/brine/internal/notify"
	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/saltbe"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
	"github.com/LucasUltremare/brine/internal/update"
	"github.com/LucasUltremare/brine/internal/vault"
	"github.com/LucasUltremare/brine/internal/vicent"
	"github.com/LucasUltremare/brine/internal/watch"
	"github.com/LucasUltremare/brine/internal/web"
)

var version = "0.1.0-dev"

// commit is the source commit, stamped by scripts/install.sh.
var commit = ""

// defaultImage is the session image. Release builds set it (-ldflags -X) to
// the image published with that release; a source build uses its own.
var defaultImage = "brine-base:dev"

// errRestart: up() stopped to start again on a new binary (an update).
var errRestart = errors.New("restart")

const usage = `brine — your AI dev server

  brine                      start Brine if needed and open it in the browser

Daemon:
  brine up [--runtime podman|docker] [--image REF] [--max N] [--listen 127.0.0.1:7433]
           [--mcp-listen 127.0.0.1:7434 | off]
  brine start                start the daemon in the background if it is not running
  brine doctor               check this computer (runtime, image, git, data folder, accounts)
  brine update [--check]     get the new version from GitHub, rebuild and restart (sessions keep running)
  brine status
  brine ui [--open]          print (or open) the sign-in link for this computer

Devices and network:
  brine pair [--base URL] [--view]
                             show a QR and a one-time code to add a phone or laptop
                             (--view: it can watch and get notifications, not type)
  brine devices [ls | revoke ID]
  brine net [status | lan on|off | tailscale on|off|logout]
  brine net cloudflare on|off|test [--hostname H] [--token-stdin]

Accounts (Claude, Codex, Gemini, Antigravity, GitHub):
  brine accounts             list them
  brine accounts connect claude|codex|github   run the official sign-in here
  brine accounts add github                    connect one more GitHub account
  brine accounts token claude | key claude|codex|gemini|antigravity   paste a token or API key (hidden)
  brine accounts disconnect NAME

Projects:
  brine project add PATH [--name NAME]
  brine project create NAME [--owner ORG] [--account github-ID] [--public] [--description TEXT]
  brine project ls
  brine project update NAME [--merge | --use-remote]
                             new commits from its remote. When its folder has commits of its
                             own: merge them, or take the remote's (a backup branch keeps yours)

Sessions:
  brine session new --project P --cli claude|codex|gemini|antigravity|shell [--name N] [--ref REF] [--wait]
  brine session ls [--stats] [--all]
  brine session screen NAME
  brine session pause|resume|stop|start NAME
  brine session rm NAME [--purge | --keep-workspace]   (default: to the trash)
  brine attach NAME          open a session's terminal right here
  brine top                  live list of sessions

Brine agent and orchestrators:
  brine ask [--cli claude|codex|gemini]   talk to the Brine agent (it drives sessions for you)
  brine mcp add [claude | codex | gemini] let your own CLI drive Brine (brine mcp: from another computer)
  brine autonomy [ask | assist | autopilot]
  brine approvals [ls | all | approve ID | deny ID]
  brine audit                what orchestrators and you did
  brine publish SESSION [--to BRANCH]     push a session's branch to GitHub (never forced)
  brine takeover|handback SESSION         keep orchestrators off a session, or give it back

Organize:
  brine folder [ls | add NAME [--parent ID] | rm ID | mv session|project NAME FOLDER_ID]
  brine trash [ls | restore NAME | empty]

Benchmark:
  brine bench --project P [--cli shell] [-n 20] [--concurrency 1]

Data dir: $BRINE_DATA_DIR or the OS default (` + "`brine status`" + ` prints it).
`

func main() {
	if len(os.Args) < 2 {
		if err := openCmd(nil); err != nil {
			fmt.Fprintln(os.Stderr, "brine:", err)
			os.Exit(1)
		}
		return
	}
	var err error
	switch os.Args[1] {
	case "open":
		err = openCmd(os.Args[2:])
	case "pair":
		err = pairCmd(os.Args[2:])
	case "devices":
		err = devicesCmd(os.Args[2:])
	case "net":
		err = netCmd(os.Args[2:])
	case "attach":
		err = attachCmd(os.Args[2:])
	case "top":
		err = topCmd(os.Args[2:])
	case "folder":
		err = folderCmd(os.Args[2:])
	case "trash":
		err = trashCmd(os.Args[2:])
	case "accounts", "account":
		err = accountsCmd(os.Args[2:])
	case "ask":
		err = askCmd(os.Args[2:])
	case "mcp":
		err = mcpCmd(os.Args[2:])
	case "autonomy":
		err = autonomyCmd(os.Args[2:])
	case "approvals", "approval":
		err = approvalsCmd(os.Args[2:])
	case "audit":
		err = auditCmd(os.Args[2:])
	case "publish":
		err = publishCmd(os.Args[2:])
	case "takeover":
		err = takeoverCmd(os.Args[2:], true)
	case "handback":
		err = takeoverCmd(os.Args[2:], false)
	case "up":
		err = up(os.Args[2:])
		if errors.Is(err, errRestart) {
			err = restartSelf()
		}
	case "start":
		err = startCmd()
	case "doctor":
		err = doctorCmd(os.Args[2:])
	case "update", "upgrade":
		err = updateCmd(os.Args[2:])
	case "status":
		err = status()
	case "ui":
		err = uiCmd(os.Args[2:])
	case "project":
		err = project(os.Args[2:])
	case "session":
		err = sessionCmd(os.Args[2:])
	case "bench":
		err = bench(os.Args[2:])
	case "version", "--version":
		fmt.Println("brine", version)
	case "image":
		// The session image this build uses (the installer pulls it).
		fmt.Println(envOr("BRINE_IMAGE", defaultImage))
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "brine:", err)
		os.Exit(1)
	}
}

// ---------- daemon ----------

func up(args []string) error {
	fs := flag.NewFlagSet("up", flag.ExitOnError)
	runtimeName := fs.String("runtime", "", "podman or docker (default: auto)")
	image := fs.String("image", envOr("BRINE_IMAGE", defaultImage), "session image")
	max := fs.Int("max", 8, "maximum active sessions")
	spares := fs.Int("spares", 1, "ready clones kept per project (0 disables)")
	listen := fs.String("listen", envOr("BRINE_LISTEN", "127.0.0.1:7433"), "web UI address on this computer (loopback; other devices use Settings → Network)")
	mcpListen := fs.String("mcp-listen", envOr("BRINE_MCP_LISTEN", "127.0.0.1:7434"), `MCP endpoint for orchestrators and the Brine agent ("off" disables). On Linux, use an address containers reach, e.g. the docker0 address`)
	previewPorts := fs.String("preview-ports", envOr("BRINE_PREVIEW_PORTS", "7440"), `first of the ports that show sessions' web servers, one per session ("off" disables)`)
	vicentPorts := fs.String("vicent-ports", envOr("BRINE_VICENT_PORTS", "7436"), `first of the two ports of the Vicent tab, its interface and its frames ("off" disables the tab)`)
	mcpContainerURL := fs.String("mcp-container-url", os.Getenv("BRINE_MCP_CONTAINER_URL"), "MCP URL as the Brine agent's container sees it (default: derived from --mcp-listen)")
	fs.Parse(args)

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	data := paths.DataDir()
	if !filepath.IsAbs(data) {
		return fmt.Errorf("cannot tell where to keep Brine's data (got %q): set HOME or BRINE_DATA_DIR", data)
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(data, 0o700)

	// Resolved now: an update replaces the file this process runs from.
	exe, _ := os.Executable()
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	var restarting atomic.Bool

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	be, info, err := env.Choose(ctx, *runtimeName)
	if err != nil {
		return err
	}
	log.Info("runtime", "backend", info.Backend, "flavor", info.Flavor, "version", info.Version, "rootless", info.Rootless)
	if info.Remote {
		log.Error("podman forwards to a remote service (Podman Desktop's machine?) that cannot see this computer's folders: sign-ins and sessions will fail. Install podman here and run `podman system connection rm --all`; `brine doctor` explains.")
	} else if !info.Rootless {
		log.Warn("the container runtime is not rootless: a container escape would be root on this machine. Podman rootless is recommended on Linux.")
	}
	if env.NeedsChown(info.Rootless) {
		// Brine runs as root with a rootful runtime: the daemon hands each
		// session's folders to uid 1000 (env.ChownTree), and its own git
		// commands must accept clones owned by that user.
		log.Info("rootful runtime as root: session folders are given to uid 1000 before each container starts")
		if err := trustAllRepos(data); err != nil {
			log.Warn("could not set up git for clones owned by uid 1000", "err", err)
		}
	}
	if ok, _ := be.ImagePresent(ctx, *image); !ok {
		puller, canPull := be.(interface {
			Pull(context.Context, string) error
		})
		if canPull && strings.Contains(*image, "/") {
			// A published image (a release install): fetch it in the
			// background; sessions can start once it is here.
			log.Info("pulling the session image", "image", *image)
			go func() {
				if err := puller.Pull(context.Background(), *image); err != nil {
					log.Warn("could not pull the session image", "image", *image, "err", err)
					return
				}
				log.Info("session image ready", "image", *image)
			}()
		} else {
			log.Warn("session image not found locally; session creation will fail until it is built or pulled", "image", *image)
		}
	}

	st, err := store.Open(paths.DB(data))
	if err != nil {
		return err
	}
	defer st.Close()
	m := session.New(st, be, gitx.New(), session.Config{DataDir: data, Image: *image, MaxActive: *max, Spares: *spares})
	hub := events.New(1000)
	m.SetEvents(hub)
	if rep, err := m.Reconcile(ctx); err != nil {
		log.Warn("reconcile failed", "err", err)
	} else {
		log.Info("reconciled", "stopped", rep.MarkedStopped, "missing", rep.MarkedMissing, "orphans_removed", rep.RemovedOrphans)
	}

	// Only the images of Brine's own releases: one the user chose or built is
	// theirs to keep.
	if cleaner, ok := be.(imageCleaner); ok && *image == defaultImage && strings.Contains(defaultImage, "/") {
		go removeOldImages(ctx, cleaner, *image, log)
	}

	go m.WatchAttention(ctx, time.Second)
	if err := m.WarmUp(ctx); err != nil {
		log.Warn("preparing spare clones failed", "err", err)
	}

	host, port, err := net.SplitHostPort(*listen)
	if err != nil {
		return fmt.Errorf("--listen: %w", err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("--listen must be a loopback address; turn on local network, Tailscale or Cloudflare in Settings → Network instead")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		return fmt.Errorf("--listen: bad port %q", port)
	}
	token, err := api.LoadOrCreateToken(filepath.Join(data, "ui-token"))
	if err != nil {
		return err
	}
	pairKey, err := api.LoadOrCreatePairingKey(filepath.Join(data, "pairing.key"))
	if err != nil {
		return err
	}
	vlt, err := vault.Open(ctx, st, vault.KeySource{
		Mode: envOr("BRINE_KEYRING", "auto"), Account: session.InstanceID(data), File: filepath.Join(data, "vault.key"),
	})
	if err != nil {
		return fmt.Errorf("vault: %w", err)
	}
	if vlt.Where == "file" {
		log.Warn("no system keychain: the vault key is a 0600 file in the data dir", "file", filepath.Join(data, "vault.key"))
	}
	accts := accounts.New(accounts.Config{Store: st, Vault: vlt, DataDir: data, Image: *image, Instance: session.InstanceID(data)})
	m.SetCredentials(accts)
	auth := &api.Auth{Token: token, Port: port, Store: st, PairingKey: pairKey, Instance: randomHex(8)}

	// Orchestrator: MCP tools, approvals, audit log, publishing.
	tokens, err := orch.LoadTokens(filepath.Join(data, "mcp.key"), st)
	if err != nil {
		return err
	}
	tokens.AgentSession = func(ctx context.Context, id string) (string, bool) {
		x, err := m.Get(ctx, id)
		if err != nil || x.Status == store.StatusDeleted || x.Status == store.StatusTrashed || !m.IsAgent(ctx, x) {
			return "", false
		}
		return x.Name, true
	}
	tokens.MemorySession = func(ctx context.Context, id string) (string, bool) {
		x, err := m.Get(ctx, id)
		if err != nil || x.Status == store.StatusDeleted || x.Status == store.StatusTrashed || m.IsAgent(ctx, x) {
			return "", false
		}
		return x.Name, true
	}
	gate := &orch.Gate{St: st, Pub: hub}
	// The optional Saltbe account. BRINE_SALTBE_URL names another auth
	// service (the OpenID Connect issuer), or "off" for no account at all.
	// BRINE_SALTBE_CLIENT_ID overrides Brine's public client id.
	saltbeIssuer := saltbe.IssuerOr(os.Getenv("BRINE_SALTBE_URL"))
	if saltbeIssuer != "off" {
		if err := saltbe.ValidIssuer(saltbeIssuer); err != nil {
			log.Warn("the Saltbe account stays off", "err", err)
		}
	}
	saltbeAccount := &saltbe.Account{Issuer: saltbeIssuer, ClientID: os.Getenv("BRINE_SALTBE_CLIENT_ID"),
		Secrets: vlt, Settings: st, Log: log}
	// Chip (internal/chip): Saltbe's memory for agents, used instead of
	// Brine's memory only when the person turns it on and the account has
	// it. BRINE_CHIP_URL names another Chip server, or "off".
	chipSvc := &chip.Service{Server: chip.ServerOr(os.Getenv("BRINE_CHIP_URL")), AccountPage: strings.TrimRight(saltbeIssuer, "/") + "/account",
		Account: saltbeAccount, Settings: st, Secrets: vlt, Log: log}
	if chipSvc.Server != "off" {
		if err := chip.ValidServer(chipSvc.Server); err != nil {
			log.Warn("Chip stays off", "err", err)
		}
	}
	saltbeAccount.WantChip = chipSvc.Wanted
	// With Chip (not Chip Cloud), Brine keeps the account's notes here,
	// sealed by Chip's server: nobody installs chip-vault (docs/chip.md).
	chipSvc.VaultDir = filepath.Join(data, "chip-vault")
	go chipSvc.RunVault(ctx, 30*time.Second)
	// Memory (docs/memory-design.md): opened only while memory.enabled is
	// on; off, nothing is opened or created.
	mem := &memory.Switch{Settings: st, Path: paths.Memory(data),
		Options: memory.Options{
			Audit: func(ctx context.Context, e memory.AuditEntry) {
				gate.Audit(ctx, store.AuditEntry{Actor: e.Actor, Action: e.Action, Target: e.Target, Detail: e.Detail, Outcome: "ok"})
			},
			Publish: func(typ string, d any) { hub.Publish(typ, d) },
		},
		// The secrets Brine holds are removed from memory by value.
		Known: func(ctx context.Context) []string {
			return append(vlt.Values(ctx), tokens.External(ctx), token)
		}}
	defer mem.Close()
	publisher := &orch.Publisher{Backend: be, Image: *image, Instance: session.InstanceID(data), St: st,
		GitHub: accts.GitHubDir}
	githubRepos := &orch.GitHubRepos{Backend: be, Image: *image, Instance: session.InstanceID(data),
		GitHub: accts.GitHubDir, Dir: filepath.Join(data, "repos")}
	m.SetRemoteFetcher(githubRepos.FetchTracking)
	// The project's Files screen (internal/projfiles): hand edits to main,
	// and the .env files Brine keeps out of git, which new sessions get.
	files := &projfiles.Service{St: st, DataDir: data, Secrets: vlt, Pusher: projfiles.OrchPusher{P: publisher},
		Fallback: githubRepos.FetchTracking, Publish: func(typ string, d any) { hub.Publish(typ, d) },
		Identity: func(ctx context.Context, p store.Project) (string, string) {
			if n, e := gitIdentity(ctx, p.HostPath); n != "" && e != "" {
				return n, e
			}
			for _, a := range accts.GitHubAccounts(ctx) {
				if a.Login != "" {
					return a.Login, a.Login + "@users.noreply.github.com"
				}
			}
			return "", ""
		}}
	m.SetProjectEnv(files.EnvFiles)
	// Tasks: queued ones start while sessions are under the cap; running ones
	// are watched until they come back for review (internal/tasks).
	scheduler := &tasks.Scheduler{St: st, S: tasks.ManagerSessions{M: m}, Events: hub, Log: log, Audit: gate.Audit,
		Importer:  tasks.OrchImporter{P: publisher, M: m},
		Publisher: tasks.OrchPublisher{P: publisher, Remember: func(ctx context.Context, id, url string) { _ = m.SetPRURL(ctx, id, url) }},
		Memory:    taskMemory{sw: mem, chip: chipSvc, m: m, log: log}}
	go scheduler.Run(ctx, 2*time.Second)
	sessionMemory := taskMemory{sw: mem, chip: chipSvc, m: m, log: log}
	// Gunter, the MCP firewall and security auditor (internal/gunter): off
	// by default; nothing is downloaded or started until the person
	// installs it and turns it on in its tab.
	var gm *gunter.Manager
	if ec, ok := be.(interface {
		ExecCommand(string, []string) (string, []string, []string, error)
	}); ok {
		gm = gunter.New(gunter.Config{DataDir: data, Instance: session.InstanceID(data), Image: *image, Backend: be,
			Command: ec.ExecCommand, Settings: st, Secrets: vlt, Projects: st.Projects,
			Fetcher: &update.Fetcher{Repo: gunter.Repo, UserAgent: "brine/" + version, Signed: githubRepos},
			EnvBin:  os.Getenv("BRINE_GUNTER_BIN"), Log: log,
			Publish: func(typ string, d any) { hub.Publish(typ, d) }})
	}
	orchestrator := &orch.Orchestrator{M: m, Gate: gate, Version: version, DataDir: data, Publisher: publisher, Log: log, Tasks: scheduler, Memory: mem,
		Repos: githubRepos,
		Chip:  chipSvc, SessionBrief: func(ctx context.Context, id string) string {
			x, err := m.Get(ctx, id)
			if err != nil {
				return ""
			}
			return sessionMemory.SessionBrief(ctx, x)
		}}
	// Local AI (beta): Ollama on this computer, called only when asked.
	hw := hwinfo.New()
	localAI := &localai.Service{St: st, Log: log, Publish: func(typ string, d any) { hub.Publish(typ, d) },
		Machine: func(ctx context.Context) (localai.Machine, error) { return localAIMachine(hw.Get(ctx, false)), nil }}
	var mcpSrv *http.Server
	mcpURL := ""
	if *mcpListen != "off" && *mcpListen != "" {
		ml, err := net.Listen("tcp", *mcpListen)
		if err != nil {
			return fmt.Errorf("--mcp-listen: %w", err)
		}
		_, mport, _ := net.SplitHostPort(ml.Addr().String())
		mcpURL = "http://" + ml.Addr().String() + "/mcp"
		cu := *mcpContainerURL
		loopback := false
		sockDir := ""
		listeners := []net.Listener{ml}
		// Rootless Podman on Linux: containers cannot reach the host's
		// loopback unless all of it is opened to them. Give the ones that talk
		// to Brine a socket instead.
		if h, _, _ := net.SplitHostPort(ml.Addr().String()); cu == "" && runtime.GOOS == "linux" && info.Backend == "podman" &&
			info.Rootless && !info.Remote && isLoopback(h) && !selinuxEnforcing() {
			if sl, dir, err := listenHostSocket(data); err != nil {
				log.Warn("MCP: no socket for containers; using the network", "err", err)
			} else {
				listeners, sockDir = append(listeners, sl), dir
				cu = env.SocketURL + "/mcp"
			}
		}
		if cu == "" {
			gw := env.HostGatewayName
			if info.Backend == "podman" {
				gw = "host.containers.internal"
				// Rootless Podman's slirp4netns sends host.containers.internal
				// to a host address the endpoint does not listen on; give
				// Brine's own machine the host's loopback instead.
				if h, _, _ := net.SplitHostPort(ml.Addr().String()); info.Rootless && isLoopback(h) && haveSlirp() {
					gw, loopback = env.HostLoopbackAddr, true
				}
			}
			cu = "http://" + gw + ":" + mport + "/mcp"
		}
		// Rootful Podman on Linux: containers on its default network reach
		// the host at that network's gateway, not at 127.0.0.1. Listen there
		// too, and point the Brine agent at it.
		if runtime.GOOS == "linux" && info.Backend == "podman" && !info.Rootless && *mcpContainerURL == "" {
			if h, _, _ := net.SplitHostPort(ml.Addr().String()); isLoopback(h) {
				if ip := podmanGateway(); ip == "" {
					log.Warn("MCP: cannot find rootful Podman's network gateway; the Brine agent may not reach Brine")
				} else if bl, err := listenFreebind(net.JoinHostPort(ip, mport)); err != nil {
					log.Warn("MCP: cannot listen on Podman's gateway; the Brine agent may not reach Brine", "err", err)
				} else {
					listeners = append(listeners, bl)
					cu = "http://" + bl.Addr().String() + "/mcp"
					log.Info("MCP endpoint for containers", "url", cu)
				}
			}
		}
		m.SetAgent(session.AgentConfig{MCPURL: cu, Token: tokens.Agent, HostLoopback: loopback, HostSocket: sockDir})
		// Coding sessions: the memory tools only (Chip's while it is on),
		// and the project's brief as their CLI starts.
		m.SetMemory(session.MemoryConfig{Token: tokens.Memory, On: sessionMemory.MemoryOn, Brief: sessionMemory.SessionBrief})
		// Local AI (beta): sessions with a local model reach it only through
		// the /llm/ proxy on this same endpoint (internal/llmproxy).
		m.SetLocal(session.LocalConfig{URL: strings.TrimSuffix(cu, "/mcp") + llmproxy.Prefix, Token: tokens.LLM,
			HostLoopback: loopback, HostSocket: sockDir, Prepare: localAI.PrepareSession, Normalize: localai.NormalizeName})
		llm := &llmproxy.Proxy{Check: tokens.CheckLLM, Log: log,
			Resolve: func(ctx context.Context, id string) (llmproxy.Target, error) {
				model, err := m.LocalModel(ctx, id)
				if err == nil {
					return llmproxy.Target{BaseURL: localAI.URL(ctx), Model: localai.ContextModel(model)}, nil
				}
				// Brine's chat: each conversation picks its model, which
				// was readied (and checked for tools) for local use.
				if m.IsChatMachine(ctx, id) {
					return llmproxy.Target{BaseURL: localAI.URL(ctx), Allow: localai.IsContextModel}, nil
				}
				return llmproxy.Target{}, err
			}}
		endpoints := http.NewServeMux()
		endpoints.Handle(llmproxy.Prefix+"/", llm)
		if gm != nil {
			// The servers Gunter guards: for coding sessions while Gunter is on
			// for their project, through this endpoint, with their own token.
			m.SetGunter(session.GunterConfig{Token: tokens.Gunter, Route: gm.Route,
				Denied: func(_ context.Context, x store.Session, err error) {
					hub.Publish(gunter.EventDenied, map[string]string{"id": x.ID, "name": x.Name, "project_id": x.ProjectID, "error": err.Error()})
				}})
			endpoints.Handle(gunter.PathPrefix, &gunter.Proxy{M: gm, Session: func(ctx context.Context, tok string) (store.Session, bool) {
				id, ok := tokens.CheckGunter(tok)
				if !ok {
					return store.Session{}, false
				}
				return m.GunterSession(ctx, id)
			}})
		}
		endpoints.Handle("/", orchestrator.MCPHandler(tokens))
		// No write timeout: wait_for_session and approvals hold a call open,
		// and local models answer slowly.
		mcpSrv = &http.Server{Handler: endpoints, ReadHeaderTimeout: 10 * time.Second}
		// Linux Docker Engine (also inside WSL): containers reach the host at
		// the docker0 address, not at 127.0.0.1. Listen there too.
		if runtime.GOOS == "linux" && info.Backend == "docker" && info.Flavor == "docker" && *mcpContainerURL == "" {
			if h, _, _ := net.SplitHostPort(ml.Addr().String()); net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback() {
				if ip := bridgeIP(ifaceAddrs); ip != "" {
					if bl, err := net.Listen("tcp", net.JoinHostPort(ip, mport)); err == nil {
						listeners = append(listeners, bl)
						log.Info("MCP endpoint for containers", "url", "http://"+bl.Addr().String()+"/mcp")
					} else {
						log.Warn("MCP: cannot listen on the docker bridge; the Brine agent may not reach Brine", "err", err)
					}
				}
			}
		}
		for _, l := range listeners {
			go func() {
				if err := mcpSrv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Error("MCP listener stopped", "err", err)
				}
			}()
		}
		log.Info("MCP endpoint", "url", mcpURL, "for_agent", cu)
	}

	// Web Push: the VAPID key lives in the data folder. The contact is what
	// push services may use to reach the operator (BRINE_PUSH_CONTACT).
	var push *notify.Service
	if vapid, err := notify.LoadVAPID(filepath.Join(data, "push.key"), os.Getenv("BRINE_PUSH_CONTACT")); err != nil {
		log.Warn("web push is off", "err", err)
	} else {
		push = &notify.Service{St: st, VAPID: vapid, Log: log}
		go push.Run(ctx, hub)
	}

	// The repository watcher (internal/watch): off unless watch.enabled is
	// on; it only reads the remotes and never touches a session's clone.
	repoWatch := &watch.Watcher{St: st, Log: log, ReadRemote: githubRepos.ListHeads,
		Publish: func(typ string, d any) { hub.Publish(typ, d) }}
	go repoWatch.Run(ctx, 30*time.Second)
	orchestrator.ProjectUpdated = repoWatch.Updated

	apiSrv := &api.Server{M: m, Hub: hub, Info: info, Version: version, Image: *image, Listen: *listen, Log: log,
		Auth: auth, VaultWhere: vlt.Where, DataDir: data, Accounts: accts,
		Orch: orchestrator, Tokens: tokens, MCPURL: mcpURL, Push: push,
		Saltbe: saltbeAccount,
		Chip:   chipSvc,
		Chat:   &chat.Service{St: st, M: m, Hub: hub, Log: log},
		GitHub: githubRepos,
		Tasks:  scheduler,
		// Brine runs on the host even when sessions run in Podman, so
		// this is the host's hardware.
		Hardware: hw,
		Memory:   mem,
		Watch:    repoWatch,
		Files:    files,
		LocalAI:  localAI}
	if mcpURL != "" {
		// CLIs on other computers: /mcp on the web address, signed in over
		// OAuth and approved on a paired device (internal/mcpauth).
		remote := &mcpauth.Server{St: st, Audit: gate.Audit, Log: log,
			Publish: func(typ string, d any) { hub.Publish(typ, d) },
			Ask:     func(ctx context.Context, id, name string) { push.NotifyFull(ctx, notify.MCPRequestMessage(id, name)) },
			Serve: func(w http.ResponseWriter, r *http.Request, actor string) {
				orchestrator.ServeMCP(w, r, orch.Caller{Actor: actor})
			}}
		apiSrv.Remote, auth.MCP = remote, remote
	}
	updater := &update.Service{Version: version, Commit: commit, Src: update.SourceDir(), Exe: exe,
		Runtime: info.Backend, LogFile: filepath.Join(data, "update.log"), Log: log,
		Publish: func(typ string, d any) { hub.Publish(typ, d) },
		Signed:  githubRepos,
		Restart: func() { restarting.Store(true); stop() },
		Auto:    func(ctx context.Context) bool { return api.AutoUpdate(ctx, st) }}
	apiSrv.Update = updater
	if gm != nil {
		gh := gunter.Hooks{
			Sessions: gunterSessions{m: m, pub: tasks.OrchPublisher{P: publisher,
				Remember: func(ctx context.Context, id, url string) { _ = m.SetPRURL(ctx, id, url) }}},
			Lesson: sessionMemory.GunterLesson,
			Audit: func(ctx context.Context, actor, action, target, detail, outcome string) {
				gate.Audit(ctx, store.AuditEntry{Actor: actor, Action: action, Target: target, Detail: detail, Outcome: outcome})
			}}
		apiSrv.Gunter, apiSrv.GunterHooks = gm, gh
		go gm.Run(ctx, 15*time.Second)
		go gm.Forward(ctx, gunterGate{gate})
		go gm.Serve(ctx, gh)
	}
	go updater.Run(ctx, 20*time.Second, 6*time.Hour)
	// The Vicent tab (internal/vicent): nothing is downloaded or started
	// until the person installs and opens it.
	var vm *vicent.Manager
	if *vicentPorts != "off" && *previewPorts != "off" {
		vm = vicent.New(vicent.Config{DataDir: data, Instance: session.InstanceID(data), Image: *image,
			Backend: be, Creds: accts, Settings: st, EnvBin: os.Getenv("BRINE_VICENT_BIN"), Log: log,
			Fetcher: &update.Fetcher{Repo: vicent.Repo, UserAgent: "brine/" + version, Signed: githubRepos},
			FreeMemory: func(ctx context.Context) (uint64, bool) {
				mem := hw.Get(ctx, true).Memory
				return mem.AvailableBytes, mem.AvailableBytes > 0
			},
			Publish:    func(typ string, d any) { hub.Publish(typ, d) },
			ChatLimits: func(ctx context.Context) (map[string]int64, error) { return st.ChatLimits(ctx, time.Now()) }})
	}
	app, err := vicentApp(*vicentPorts, vm)
	if err != nil {
		return err
	}
	pv, err := startPreview(*previewPorts, host, app, m, be, st, auth, log)
	if err != nil {
		return err
	}
	defer pv.close()
	apiSrv.Preview = pv.svc
	if vm != nil && pv.app != nil {
		apiSrv.Vicent = vm
		vm.Sync(ctx)
		go vm.Run(ctx, 30*time.Second)
		hooks, appDir := bridgeHooks(pv.svc)
		bridge := &vicent.Bridge{M: vm, Sessions: bridgeSessions{m}, Dial: pv.svc.DialApp, Dir: appDir, Tunnels: hooks,
			Audit: gate.Audit, Log: log,
			Publish: func(typ string, d any) { hub.Publish(typ, d) },
			Notify: func(ctx context.Context, title, body, url string) {
				push.NotifyFull(ctx, notify.Message{Title: title, Body: body, URL: url, Tag: "v:" + url})
			}}
		bridge.Refs = referenceHooks(m, githubRepos)
		bridge.Cookies = pv.svc.CookiesFor
		apiSrv.Bridge, orchestrator.Vicent = bridge, bridge
		go bridge.StartTunnels(ctx)
		// The CLIs for Vicent: checked every few seconds (accounts), and at
		// once when a reply reaches a usage limit.
		go bridge.RunCLIs(ctx, 5*time.Second)
		go func() {
			_, _, ch, cancel := hub.Subscribe(0)
			defer cancel()
			for {
				select {
				case <-ctx.Done():
					return
				case e, ok := <-ch:
					if !ok {
						return
					}
					if e.Type == chat.EventLimit {
						bridge.CLIsChanged()
					}
				}
			}
		}()
	}
	handler := apiSrv.Handler()
	// The Chip tab frames Chip's own screens (docs/chip.md).
	frames := func(r *http.Request) []string {
		out := pv.frames(r)
		if o := chipSvc.FrameOrigin(); o != "" {
			out = append(out, o)
		}
		return out
	}
	webHandler := auth.Wrap(handler, web.HandlerFrames(frames))
	netMgr := netx.New(netx.Config{
		Store: st, Vault: vlt, Handler: webHandler, Port: portNum, DataDir: data, Log: log,
		SetHosts:     auth.SetHosts,
		Publish:      func(typ string, d any) { hub.Publish(typ, d) },
		PreviewPorts: pv.ports(), Preview: pv.handler(),
	})
	apiSrv.Net, apiSrv.Addresses = netMgr, netMgr.Addresses
	pv.net.Store(netMgr)

	sock := paths.Socket(data)
	ul, err := api.ListenUnix(sock)
	if err != nil {
		return err
	}
	tl, err := net.Listen("tcp", *listen)
	if err != nil {
		ul.Close()
		return err
	}
	unixSrv := &http.Server{Handler: api.MarkLocal(handler), ReadHeaderTimeout: 10 * time.Second}
	webSrv := &http.Server{Handler: webHandler, ReadHeaderTimeout: 10 * time.Second}
	netMgr.Start(ctx)
	go func() {
		<-ctx.Done()
		netMgr.Close()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		unixSrv.Shutdown(sctx)
		webSrv.Shutdown(sctx)
		if mcpSrv != nil {
			mcpSrv.Close()
		}
	}()
	// The trash empties itself: hourly, items older than the setting.
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			gate.Expire(ctx, 24*time.Hour)
			if gone, err := apiSrv.EmptyOldTrash(ctx); err != nil {
				log.Warn("emptying the trash", "err", err)
			} else if len(gone) > 0 {
				log.Info("trash emptied", "sessions", gone)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	if !web.Built() {
		log.Warn("web UI not built into this binary (pnpm --filter brine-ui build)")
	}
	log.Info("brined listening", "socket", sock, "web", "http://"+*listen, "data", data, "image", *image, "vault", vlt.Where)
	go func() {
		if err := webSrv.Serve(tl); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("web listener stopped", "err", err)
		}
	}()
	err = unixSrv.Serve(ul)
	_ = os.Remove(sock)
	if errors.Is(err, http.ErrServerClosed) {
		if restarting.Load() {
			log.Info("restarting on the updated brine; sessions keep running", "exe", exe)
			restartExe = exe
			return errRestart
		}
		log.Info("stopped; sessions keep running")
		return nil
	}
	return err
}

// restartExe is the binary to start again after an update.
var restartExe string

// restartSelf replaces this process with the updated brine, same arguments
// and environment (the same PID, so whatever started it still sees it).
func restartSelf() error {
	return syscall.Exec(restartExe, append([]string{restartExe}, os.Args[1:]...), os.Environ())
}

func uiCmd(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	open := fs.Bool("open", false, "open the link in the default browser")
	fs.Parse(args)
	var h struct {
		Listen string `json:"listen"`
	}
	if err := newClient().do("GET", "/api/v1/health", nil, &h); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(paths.DataDir(), "ui-token"))
	if err != nil {
		return err
	}
	link := "http://" + h.Listen + "/auth#t=" + strings.TrimSpace(string(b))
	if !*open {
		fmt.Println(link)
		return nil
	}
	return openURL(link)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = cryptorand.Read(b)
	return hex.EncodeToString(b)
}

type imageCleaner interface {
	RemoveOldImages(ctx context.Context, current string) ([]string, error)
}

// removeOldImages frees the space of earlier releases' session images: soon
// after a start (so, after an update) and now and then, for images that a
// session was still using. The current and the previous version stay.
func removeOldImages(ctx context.Context, c imageCleaner, image string, log *slog.Logger) {
	for wait := time.Minute; ; wait = 6 * time.Hour {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		removed, err := c.RemoveOldImages(ctx, image)
		if len(removed) > 0 {
			log.Info("removed the session images of earlier versions", "images", removed)
		}
		if err != nil && ctx.Err() == nil {
			log.Warn("removing old session images", "err", err)
		}
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// ---------- client ----------

type client struct{ hc *http.Client }

func newClient() client {
	sock := paths.Socket(paths.DataDir())
	return client{hc: &http.Client{
		Timeout: 6 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}},
	}}
}

func (c client) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://brine"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "connect") {
			return errors.New("the brine daemon is not running (start it with `brine up`)")
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s (HTTP %d)", e.Error, resp.StatusCode)
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func status() error {
	fmt.Println("data dir:", paths.DataDir())
	var h map[string]any
	if err := newClient().do("GET", "/api/v1/health", nil, &h); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(h, "", "  ")
	fmt.Println(string(b))
	return nil
}

func project(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: brine project add PATH [--name N] | create NAME | ls | update NAME")
	}
	c := newClient()
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("project add", flag.ExitOnError)
		name := fs.String("name", "", "project name")
		path := ""
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			path, args = args[1], append([]string{args[0]}, args[2:]...)
		}
		fs.Parse(args[1:])
		if path == "" {
			path = fs.Arg(0)
		}
		if path == "" {
			return errors.New("missing PATH")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		var p store.Project
		if err := c.do("POST", "/api/v1/projects", map[string]string{"path": abs, "name": *name}, &p); err != nil {
			return err
		}
		fmt.Printf("added project %s (%s)\n", p.Name, p.HostPath)
	case "create":
		fs := flag.NewFlagSet("project create", flag.ExitOnError)
		owner := fs.String("owner", "", "an organization (default: the GitHub account itself)")
		account := fs.String("account", "", "the GitHub account, as in `brine accounts` (default: the default one)")
		public := fs.Bool("public", false, "anyone can see the repository (default: private)")
		description := fs.String("description", "", "one line about it")
		name := ""
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			name, args = args[1], append([]string{args[0]}, args[2:]...)
		}
		fs.Parse(args[1:])
		rest := fs.Args()
		if name == "" && len(rest) > 0 {
			name, rest = rest[0], rest[1:]
		}
		if name == "" || len(rest) > 0 {
			return errors.New("usage: brine project create NAME [--owner ORG] [--account github-ID] [--public] [--description TEXT]")
		}
		var out struct {
			Project store.Project `json:"project"`
			Repo    orch.Repo     `json:"repo"`
		}
		if err := c.do("POST", "/api/v1/github/repos", map[string]any{"name": name, "owner": *owner, "account": *account,
			"private": !*public, "description": *description}, &out); err != nil {
			return err
		}
		fmt.Printf("created https://github.com/%s\nadded project %s (%s)\n", out.Repo.FullName, out.Project.Name, out.Project.HostPath)
	case "ls":
		var ps []store.Project
		if err := c.do("GET", "/api/v1/projects", nil, &ps); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tPATH")
		for _, p := range ps {
			fmt.Fprintf(tw, "%s\t%s\n", p.Name, p.HostPath)
		}
		tw.Flush()
	case "update":
		how := map[string]string{"--merge": orch.DivergedMerge, "--use-remote": orch.DivergedRemote}
		if len(args) < 2 || len(args) > 3 || (len(args) == 3 && how[args[2]] == "") {
			return errors.New("usage: brine project update NAME [--merge | --use-remote]")
		}
		req := map[string]string{}
		if len(args) == 3 {
			req["diverged"] = how[args[2]]
		}
		var u orch.ProjectUpdate
		if err := c.do("POST", "/api/v1/projects/"+url.PathEscape(args[1])+"/update", req, &u); err != nil {
			if len(args) == 2 && strings.Contains(err.Error(), "only in its folder") {
				return fmt.Errorf("%w\nadd --merge to keep both, or --use-remote to take the remote's (a backup branch keeps yours)", err)
			}
			return err
		}
		if u.Commits == 0 {
			fmt.Printf("%s is up to date (%s)\n", args[1], u.Branch)
		} else {
			fmt.Printf("%s: %d new commits on %s (%.7s → %.7s)\n", args[1], u.Commits, u.Branch, u.Old, u.New)
		}
		if u.Backup != "" {
			fmt.Printf("what the folder had before is in the branch %s\n", u.Backup)
		}
	default:
		return fmt.Errorf("unknown project command %q", args[0])
	}
	return nil
}

type createResp struct {
	Session store.Session   `json:"session"`
	Timings session.Timings `json:"timings"`
}

func sessionCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: brine session new|ls|screen|pause|resume|stop|start|rm")
	}
	c := newClient()
	switch args[0] {
	case "new":
		fs := flag.NewFlagSet("session new", flag.ExitOnError)
		proj := fs.String("project", "", "project name")
		cli := fs.String("cli", "claude", "claude | codex | gemini | antigravity | local (beta) | shell")
		model := fs.String("model", "", "for --cli local: an installed local model that can call tools, such as qwen3:14b")
		name := fs.String("name", "", "session name (default: <project>-N)")
		ref := fs.String("ref", "", "git ref to start from (default: HEAD)")
		wait := fs.Bool("wait", true, "wait until the CLI has drawn its first screen")
		fs.Parse(args[1:])
		var r createResp
		if err := c.do("POST", "/api/v1/sessions", session.CreateRequest{Project: *proj, CLI: *cli, Model: *model, Name: *name, Ref: *ref, WaitReady: *wait}, &r); err != nil {
			return err
		}
		t := r.Timings
		src := "fresh clone"
		if t.FromSpare {
			src = "spare clone"
		}
		fmt.Printf("session %s ready in %d ms (remote %d, %s %d, container %d, launch %d, first screen %d)\n",
			r.Session.Name, t.TotalMs, t.RemoteMs, src, t.CloneMs, t.ContainerMs, t.LaunchMs, t.ReadyMs)
	case "ls":
		fs := flag.NewFlagSet("session ls", flag.ExitOnError)
		stats := fs.Bool("stats", false, "include CPU and memory")
		all := fs.Bool("all", false, "include Brine's own machine (where Ask Brine runs)")
		fs.Parse(args[1:])
		q := ""
		if *stats {
			q = "?stats=1"
		}
		var vs []session.View
		if err := c.do("GET", "/api/v1/sessions"+q, nil, &vs); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tPROJECT\tCLI\tSTATUS\tCONTAINER\tCPU\tMEM\tBRANCH")
		for _, v := range vs {
			if v.Project == session.AgentProject && !*all {
				continue
			}
			cpu, mem := "-", "-"
			if v.Stats != nil {
				cpu = fmt.Sprintf("%.1f%%", v.Stats.CPUPercent)
				mem = fmt.Sprintf("%d MiB", v.Stats.MemBytes>>20)
			}
			status := v.Status
			if v.Error != "" {
				status += " (" + v.Error + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Project, v.CLI, status, v.ContainerState, cpu, mem, v.Branch)
		}
		tw.Flush()
	case "screen":
		if len(args) < 2 {
			return errors.New("usage: brine session screen NAME")
		}
		var r struct{ Text string }
		if err := c.do("GET", "/api/v1/sessions/"+args[1]+"/screen", nil, &r); err != nil {
			return err
		}
		fmt.Print(r.Text)
	case "pause", "resume", "stop", "start":
		if len(args) < 2 {
			return fmt.Errorf("usage: brine session %s NAME", args[0])
		}
		var x store.Session
		if err := c.do("POST", "/api/v1/sessions/"+args[1]+"/"+args[0], nil, &x); err != nil {
			return err
		}
		fmt.Printf("%s: %s\n", x.Name, x.Status)
	case "rm":
		fs := flag.NewFlagSet("session rm", flag.ExitOnError)
		purge := fs.Bool("purge", false, "also delete the workspace, including uncommitted work")
		keep := fs.Bool("keep-workspace", false, "keep the workspace on disk")
		name := ""
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			name, args = args[1], append([]string{args[0]}, args[2:]...)
		}
		fs.Parse(args[1:])
		if name == "" {
			name = fs.Arg(0)
		}
		if name == "" || (*purge && *keep) {
			return errors.New("usage: brine session rm NAME [--purge | --keep-workspace]")
		}
		mode, msg := "trash", "moved to the trash (brine trash restore "+name+")"
		switch {
		case *purge:
			mode, msg = "purge", "deleted, workspace included"
		case *keep:
			mode, msg = "keep", "removed; the workspace stays on disk"
		}
		if err := c.do("DELETE", "/api/v1/sessions/"+name+"?mode="+mode, nil, nil); err != nil {
			return err
		}
		fmt.Println(name, msg)
	default:
		return fmt.Errorf("unknown session command %q", args[0])
	}
	return nil
}

// ---------- benchmark ----------

func bench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	proj := fs.String("project", "", "project name")
	cli := fs.String("cli", "shell", "cli to launch")
	n := fs.Int("n", 20, "sessions to create")
	conc := fs.Int("concurrency", 1, "parallel creations")
	asJSON := fs.Bool("json", false, "print raw results as JSON")
	pause := fs.Duration("pause", 0, "wait between creations (lets spare clones refill)")
	fs.Parse(args)
	if *proj == "" {
		return errors.New("--project is required")
	}
	c := newClient()
	results := make([]session.Timings, 0, *n)
	var mu sync.Mutex
	var failures []string
	sem := make(chan struct{}, *conc)
	var wg sync.WaitGroup
	wall := time.Now()
	for i := 0; i < *n; i++ {
		if i > 0 && *pause > 0 {
			time.Sleep(*pause)
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			name := fmt.Sprintf("bench-%d-%d", time.Now().Unix()%100000, i)
			var r createResp
			err := c.do("POST", "/api/v1/sessions", session.CreateRequest{Project: *proj, CLI: *cli, Name: name, WaitReady: true}, &r)
			mu.Lock()
			if err != nil {
				failures = append(failures, err.Error())
			} else {
				results = append(results, r.Timings)
			}
			mu.Unlock()
			if err == nil {
				_ = c.do("DELETE", "/api/v1/sessions/"+name+"?mode=purge", nil, nil)
			}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(wall)
	if *asJSON {
		b, _ := json.MarshalIndent(map[string]any{"results": results, "failures": failures}, "", "  ")
		fmt.Println(string(b))
	}
	spares := 0
	for _, r := range results {
		if r.FromSpare {
			spares++
		}
	}
	fmt.Printf("cli=%s n=%d concurrency=%d ok=%d failed=%d from_spare=%d wall=%s\n", *cli, *n, *conc, len(results), len(failures), spares, elapsed.Round(time.Millisecond))
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "stage\tmin\tp50\tp95\tmax\t")
	for _, st := range []struct {
		name string
		get  func(session.Timings) int64
	}{
		{"clone", func(t session.Timings) int64 { return t.CloneMs }},
		{"container", func(t session.Timings) int64 { return t.ContainerMs }},
		{"launch", func(t session.Timings) int64 { return t.LaunchMs }},
		{"first screen", func(t session.Timings) int64 { return t.ReadyMs }},
		{"TOTAL", func(t session.Timings) int64 { return t.TotalMs }},
	} {
		vals := make([]int64, 0, len(results))
		for _, r := range results {
			vals = append(vals, st.get(r))
		}
		mn, p50, p95, mx := pct(vals)
		fmt.Fprintf(tw, "%s\t%d ms\t%d ms\t%d ms\t%d ms\t\n", st.name, mn, p50, p95, mx)
	}
	tw.Flush()
	for _, f := range failures {
		fmt.Println("failure:", f)
	}
	return nil
}

func pct(v []int64) (mn, p50, p95, mx int64) {
	if len(v) == 0 {
		return
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	at := func(p float64) int64 {
		i := int(p*float64(len(v)) + 0.5)
		if i < 1 {
			i = 1
		}
		if i > len(v) {
			i = len(v)
		}
		return v[i-1]
	}
	return v[0], at(0.50), at(0.95), v[len(v)-1]
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// haveSlirp reports whether Podman can give a container slirp4netns.
func haveSlirp() bool {
	_, err := exec.LookPath("slirp4netns")
	return err == nil
}

// gitIdentity is the name and email git commits with in a project's folder.
func gitIdentity(ctx context.Context, dir string) (string, string) {
	get := func(k string) string {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, "git", "-C", dir, "config", "--get", k).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return get("user.name"), get("user.email")
}
