# Brine

**Let AI coding agents work with full freedom, without handing them your computer.**
Brine runs Claude Code, Codex, Gemini CLI and Antigravity side by side, and you can steer
them from your phone. But it is not just a remote control for agents: it is an **isolation
layer**. Each agent works sealed in its own box, and nothing reaches your machine, your
secrets or your repository without you. Self-hosted and open source, with your own CLI
subscriptions.

> [!NOTE]
> **This is a study repository, and everything in it is still in testing.** Nothing here will
> be sold: it exists to try out ideas and contribute them to
> [SwarmBox](https://github.com/feroult/swarmbox). Expect bugs, and expect things to change
> between versions.

<p align="center">
  <img src="docs/brine-isolation.gif" alt="Three AI coding agents work in sealed boxes; one tries to read your SSH key and is stopped; finished work comes back as a reviewed pull request" width="880">
</p>

## Why isolation

An agent does its best work with wide permissions: it installs packages, runs scripts,
edits anything. On your own computer that also means it can read your SSH keys and `.env`
files, wander into your other projects, or be tricked by a malicious repository or tool into
doing all of that for someone else. Most tools that run agents make it easier to run _more_
of them; Brine makes it safe to let them loose.

- **A sealed box per agent.** Its own container and its own copy of the project. Read-only
  system, no Linux capabilities, no root, limits on CPU, memory and processes. It cannot see
  the rest of your disk, the other agents, or Brine's control socket.
- **Your secrets stay out.** Sign-ins and API keys live in an encrypted vault and never
  appear in a container's settings, logs or arguments. Terminal output is scrubbed of
  secrets before it is stored or shown.
- **Your repository stays untouched.** The agent works on a copy. Its work comes back only
  as a branch you review, with checkpoints and one-tap undo, and it is scanned for secrets
  before it becomes a pull request.
- **A hostile repository can't reach your machine.** Brine's own git ignores a repository's
  hooks and fsmonitor, so opening a project does not run its code on your computer.
- **Risky moves wait for you.** Approvals for dangerous actions, an MCP firewall
  ([Gunter](https://github.com/saltbe-dev/gunter)) on every tool call, and an audit log of
  everything.

Full freedom inside the box; nothing leaves without you. The wall is a hardened container,
not a virtual machine: [SECURITY.md](SECURITY.md) says what counts as getting through it,
and how to report it.

## Who it is for

If you want one big shared box where your agents have `sudo` and every tool, for fast
day-to-day work on your own projects, there are tools built for exactly that, and they will
feel quicker. Brine is for when what is at stake is sensitive:

- **Work that has to pass a heavy audit.** Every action is recorded, risky ones wait for an
  approval, and nothing reaches the main branch without a review.
- **Environments that must stay isolated.** One sealed box per agent, apart from your
  machine, your secrets and each other.
- **Client and company code**, which must not leak or change without a review.
- **Repositories you did not write**: opening a project does not run its code on your machine.
- **Agents working on their own** (Autopilot), where you only review what comes back.

## Why it exists

The idea came from [SwarmBox](https://github.com/feroult/swarmbox), an open source box for
running many coding agents together. Starting from it, I thought of a new structure: instead
of one box that the agents share, a sealed one for each agent, with a review before anything
comes out.

> Brine was built out of need. Day to day, I use Claude directly and a broader tool for quick
> work on my own projects. But when it is time to commit to main, or to touch anything
> sensitive, Brine is my best friend.
>
> — the maintainer

## What it does

- **Parallel agents, sealed apart.** Every session gets its own container and its own copy
  of the project: no privileges, no view of the rest of your computer, no stepping on each
  other or on your repository.
- **Reach them from anywhere.** Live terminals in the browser, the desktop app or your
  phone, with a push notification when an agent finishes or needs you. Sessions keep
  running when you close the tab.
- **Hand work off.** Ask Brine, an agent that operates Brine for you, creates sessions,
  hands out work and sums up what happened. Autopilot turns a goal into a plan and works
  through it, with "While you were away" when you come back.
- **Stay in control.** Checkpoints and one-tap undo, approvals for risky actions, an audit
  log of everything, and a branch published as a pull request when you are happy.
- **Know when the remote moves.** Optionally, Brine watches each project's GitHub remote and
  tells you about new commits on the default branch and on your sessions' branches. It only
  reads; your sessions' work is never touched.
- **Your accounts, kept safe.** Sign in once (Claude, ChatGPT, Google, GitHub, or API keys).
  Credentials live in an encrypted vault and never show up in a container's settings,
  logs or arguments.

License: [AGPL-3.0](LICENSE). Contributing: [CONTRIBUTING.md](CONTRIBUTING.md). Security:
[SECURITY.md](SECURITY.md). Code of conduct: [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
Brine™ and Saltbe™ are trademarks of Lucas Ultremare: forks are welcome under their own
name ([TRADEMARKS.md](TRADEMARKS.md)).

## Install

Linux and macOS, one command. It needs a container runtime: **Podman** (recommended on Linux
and WSL) or, on macOS, Docker Desktop, Colima or OrbStack. Docker Engine on Linux works too.

```sh
curl -fsSL https://raw.githubusercontent.com/saltbe-dev/brine/main/scripts/get-release.sh | sh
```

It downloads the release for your system, checks it against the release's `SHA256SUMS`,
pulls the matching session image, and on Linux with systemd runs Brine as a user service.
No compiler, no sudo. Options: `sh -s -- --version X.Y.Z`, `--prefix DIR`,
`--runtime podman|docker`, `--no-service`. Then:

```sh
brine          # start Brine and open it in the browser
brine doctor   # what is missing, and how to fix it
```

**Windows** runs Brine inside WSL2, and you use it from the Windows browser. In PowerShell:

```powershell
irm https://raw.githubusercontent.com/saltbe-dev/brine/main/scripts/get.ps1 | iex
```

It installs WSL with Ubuntu when missing (administrator rights, maybe a restart, then run it
again), adds rootless Podman inside it when needed, and installs the published release, like
the command above: nothing is compiled. If Podman there only forwards to Podman Desktop on
Windows, it offers to fix that (Podman Desktop keeps its containers). Keep projects inside WSL (for example
`~/code`), not on `/mnt/c`, which is slow from Linux.

**From source** (needs git, Go, Node 24 and pnpm; `--install-deps` gets them on
Ubuntu/Debian, Homebrew does on macOS):

```sh
curl -fsSL https://raw.githubusercontent.com/saltbe-dev/brine/main/scripts/get.sh | sh
```

**Updates.** Brine checks every 6 hours. **Settings → Updates** shows what changed and
updates with one click; `brine update` does the same in a terminal (`--check` only looks).
A release install downloads the new release and checks it; a source install fetches and
rebuilds. Either way Brine restarts in place, and sessions keep running.

## Use it from your phone

1. **Make Brine reachable.** In **Settings → Network**, turn on one of:
   - **Tailscale** (recommended): HTTPS from anywhere, only for your own devices. Turn on
     MagicDNS and HTTPS Certificates in the Tailscale admin console.
   - **Cloudflare Tunnel**: HTTPS on a hostname of yours.
   - **Local network**: plain HTTP on your Wi-Fi. It works, but phones only allow
     installing the app and notifications over HTTPS.
2. **Pair the phone.** In **Settings → Devices**, under **Add a device** (or with
   `brine pair`), scan the QR code with the phone, or type the one-time code. A
   view-only device (`brine pair --view`) can watch and get notifications, not type.
3. **Install it.** Open the browser's menu and choose **Add to Home Screen**, then allow
   notifications. Brine now opens like an app and tells you when an agent needs you.

Lost a phone? **Settings → Devices** (or `brine devices revoke ID`) cuts it off at once.

## CLIs and accounts

Claude Code, Codex, Gemini CLI and the Antigravity CLI (`agy`) are in the session image,
pinned. Each one has a headless browser as an MCP server named `browser` (Playwright MCP with
Chrome's headless shell), to open pages, test the web app it is building, take screenshots and read docs.
Connect them in **Settings → Accounts**:

| CLI         | Sign in with                                                                    |
| ----------- | ------------------------------------------------------------------------------- |
| Claude Code | your subscription (a token from `claude setup-token`), or an Anthropic API key  |
| Codex       | ChatGPT (device code), or an OpenAI API key                                     |
| Gemini CLI  | a Gemini API key                                                                |
| Antigravity | Google, in the sign-in terminal (`agy login --no-browser`), or a Gemini API key |
| GitHub      | `gh auth login` (with the `workflow` permission), to clone, push and open PRs   |

More than one GitHub account can be connected (**Add account** on the GitHub card, or
`brine accounts add github`). One is the default; each project can use another, chosen in its
settings, for updates, pushes and pull requests. A repository cloned with an account keeps
using it.

Brine can also create the repository: **New repository** where you pick one, **Add project →
New on GitHub**, or `brine project create NAME [--owner ORG] [--account github-ID] [--public]`.
You choose the account, the owner (the account or one of its organizations) and who can see it
(private by default). It starts with a README and becomes a project right away.

Brine's own chat uses Claude Code, Codex, Gemini CLI or Antigravity, or (beta, experimental)
Claude Code with a local model. When the account it talks through reaches its usage limit, Brine
asks which of the others to go on with, and hands it the conversation.

**Local AI (beta)** ([design notes](docs/local-ai.md)). Settings → Local AI manages models in [Ollama](https://ollama.com)
on this computer. A session with the **Local (beta)** agent runs Claude Code with one of
those models instead of Claude (`brine session new --cli local --model qwen3:14b`). Only
installed models that can call tools are offered, every local session gets a 32k-token
context (Brine makes a copy of the model with that setting, `<model>-brine-32k`, which
shares its weights), and Ollama 0.14 or later is needed. It is experimental: local models
are much weaker than Claude. With rootless Podman on a system that enforces SELinux, local
sessions and local chat are refused: their container would reach everything on the computer's
localhost.

Settings → Local AI → **Other runtimes (beta)** takes the address of a server with the
OpenAI-compatible API (LM Studio, llama.cpp's `llama-server`) and lists its models. Brine
does not install or remove them, and sessions and the chat use Ollama only: Claude Code
speaks Anthropic's Messages API, and Brine cannot check such a server's tool support or set
its context. Brine does not run Ollama in a container for you either (it would need GPU
passthrough per runtime and vendor); install it on the host.

## Develop

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

```sh
go test ./...                                         # unit tests, no runtime needed
docker buildx build --load -f image/Dockerfile -t brine-base:dev .  # or: podman build ...
go run ./cmd/brine up                                 # daemon (foreground)
go run ./cmd/brine project add ~/code/my-repo
go run ./cmd/brine session new --project my-repo --cli shell
go run ./cmd/brine session ls --stats
go run ./cmd/brine bench --project my-repo -n 20
go run ./cmd/brine ui --open                          # sign in to the web UI on this machine
go run ./cmd/brine ask                                # the Brine agent, in this terminal
go run ./cmd/brine mcp add                            # let your own Claude Code, Codex or Gemini CLI drive Brine
```

The image's Dockerfile uses `COPY --chmod`, so Docker needs BuildKit (`docker buildx`;
Docker Desktop, OrbStack and recent Docker Engine have it, Colima needs the `docker-buildx`
plugin). A plain legacy `docker build` fails on that line. Podman builds it as is. The easy
path skips the build: pull the published image of your version and point `BRINE_IMAGE` at it:

```sh
docker pull ghcr.io/saltbe-dev/brine-base:<version>   # the version `brine version` prints
BRINE_IMAGE=ghcr.io/saltbe-dev/brine-base:<version> go run ./cmd/brine up
```

On macOS with Colima, only your home folder is shared with containers: keep Brine's data
folder and your projects under it (a folder in `/private/tmp` fails with "bind source path
does not exist"). `brine doctor` warns about it.

`brine mcp add` registers `brine mcp stdio` with the CLIs installed on this computer. That
command speaks MCP on stdin and stdout and gets the token from the daemon, so there is none to
copy.

From another computer, use Brine's HTTPS address (Tailscale with HTTPS, or a Cloudflare
Tunnel; **Settings → Brine agent** shows the line ready to copy, and so does `brine mcp`):

```sh
claude mcp remove --scope user brine; claude mcp add --scope user --transport http brine https://ADDRESS/mcp; claude mcp login brine
codex mcp add brine --url https://ADDRESS/mcp
gemini mcp add --scope user --transport http brine https://ADDRESS/mcp   # then /mcp auth brine in Gemini CLI
```

The CLI signs in with OAuth: its browser opens a Brine page with a two-digit number, and every
device paired with full access is asked "NAME wants to control Brine" with three numbers. The
right one lets it in, a wrong one denies it; `brine mcp approve` does the same on this
computer. View-only devices are not asked and cannot approve. On a Tailscale address, Gemini
CLI also needs `oauth.allowPrivateNetwork` for `brine` in `~/.gemini/settings.json` (the
line Brine shows sets it). `brine mcp connections` lists the computers connected and
`brine mcp disconnect ID` (or **Remove** in Settings) cuts one off at once, calls in progress
included. Plain HTTP is refused off this computer.

This needs the MCP endpoint on (it is off with `--mcp-listen off`). Its tokens open `/mcp` on
the web address and nothing else: not the API, not the UI. The access token lasts an hour and
the refresh token rotates (using an old one revokes the connection); only their SHA-256 is
stored. What a connected CLI may do follows the same autonomy rules, and the audit log names
it `mcp:NAME`.

SSH still works when it reaches this computer with a key: `claude mcp add --scope user brine
ssh you@server /path/to/brine mcp stdio`.

The MCP endpoint listens on `127.0.0.1:7434` (`--mcp-listen`, `off` disables). The Brine
agent's container reaches it at `host.docker.internal` (Docker, Colima, OrbStack) or
`host.containers.internal` (Podman). On Linux, Brine also listens where containers reach the
host: the `docker0` address with Docker Engine, the default network's gateway with rootful
Podman, and a Unix socket mounted into the container with rootless Podman.

The web UI lives in [ui/](ui). `pnpm install && pnpm build` builds it into
`internal/web/ui`, and `go build ./cmd/brine` embeds it. For UI work, run the daemon and then
`BRINE_DEV_DAEMON=http://127.0.0.1:7433 pnpm --filter brine-ui dev`.

The web server listens on `127.0.0.1:7433` (`--listen` or `BRINE_LISTEN`). Other devices
reach it only through what you turn on in **Settings → Network** (local network, Tailscale,
Cloudflare Tunnel), and only once paired. `brine ui` prints a sign-in link
(`/auth#t=…`); the page trades it for an HttpOnly, SameSite=Strict cookie. Every request
must name a local `Host` (DNS rebinding), and every non-GET request and WebSocket must come
from the same origin (CSRF).

Web Push uses a VAPID key kept in `<data>/push.key` (made on first start). Push services may
contact the address in `BRINE_PUSH_CONTACT` (default `mailto:brine@localhost`). Pushes only go
to the big browser push services (Google, Mozilla, Apple, Microsoft), and carry a session name
and a link, never terminal output. `brine pair --view` adds a device that can only watch.

The desktop app (window plus menu bar icon) is in [desktop/](desktop).

`BRINE_DATA_DIR` moves all state (database, socket, session clones). `BRINE_RUNTIME`
forces `podman` or `docker`, and `BRINE_IMAGE` sets the session image.

The Saltbe account is optional: everything on your computer works without one, and Brine
does not contact Saltbe until you choose **Sign in with Saltbe** in Settings → Saltbe
account. The auth service is a separate, hosted service (`https://auth.saltbe.com`); this
repository has only the client. `BRINE_SALTBE_URL=off` removes the option, and another value
points Brine at another OpenID Connect issuer, written exactly as the service names itself.
It must use https; plain http is accepted only on `127.0.0.1`, `::1` or `localhost`
(local development), with a warning in the log. Brine reads the endpoints from its
`/.well-known/openid-configuration`, and every endpoint (authorization, token, userinfo,
revocation and JWKS) must be on the issuer's host, with no exception.
`BRINE_SALTBE_CLIENT_ID` sets Brine's client id (default `brine`). Brine is a public client:
no client secret, authorization code with PKCE (S256) and a redirect to a one-shot listener
on `127.0.0.1` (RFC 8252). When you open Brine from another device (Brine on a server, or
your phone), it signs in by code instead (RFC 8628): Brine shows a short code, you confirm it
on Saltbe's page, and Brine picks up the sign-in by itself. View-only devices cannot sign in
or out. Connections use TLS 1.2 or later with the normal certificate
checks (there is no setting to turn them off), follow no redirects, time out after 20
seconds and refuse answers over 64 KiB. Tokens stay in the vault; signing out revokes them.

**Chip** (optional, needs Chip on the Saltbe account): Settings → Saltbe account → **Use
Chip** makes Chip, Saltbe's memory for agents, the memory of new sessions instead of Brine's
own. Turning it on signs in to Saltbe again asking for the `chip` scope, which Brine never
asks for otherwise. Brine is only a client of Chip's server (`https://chip.saltbe.cloud`;
`BRINE_CHIP_URL` points at another one, https or a loopback http address, and `off` removes
the option): the memory tools keep their names, and Brine calls Chip with a key per project
that it makes once and keeps in the vault, never in a session. Task notes and the brief come
from Chip too. Brine's own notes stay on disk, untouched, and are not used while Chip is on;
when Chip cannot reach the notes (the person's `chip-vault` is offline) the tools say so and
nothing is written to Brine's memory instead. See [docs/chip.md](docs/chip.md).

## Layout

```
cmd/brine          daemon (`brine up`) and CLI client
cmd/brine-launch   helper inside every container: tmux + CLI start, secrets on stdin only
internal/env       EnvBackend interface, OCI backend (Podman / Docker / Colima / OrbStack), hardening
internal/gitx      per-session `git clone --local --no-hardlinks`
internal/session   session lifecycle, cap, reconcile, attention states, the Brine agent
internal/orch      MCP server, autonomy modes and approvals, audit log, publish to GitHub
internal/chat      Brine's chat: one headless run of the official CLI per turn, its stream turned into messages
internal/accounts  CLI and GitHub sign-ins (vault, mounted sign-in folders)
internal/saltbe    the optional Saltbe account (OpenID Connect client)
internal/chip      the optional Chip client (Saltbe's memory for agents), used instead of internal/memory when on
internal/hwinfo    this computer's CPU, memory and GPUs, for local AI (beta)
internal/localai   local AI (beta): Ollama models, downloads, recommendations and fit estimates
internal/llmproxy  the /llm/ proxy between local sessions and the model server
internal/store     SQLite state (pure Go driver)
internal/api       control API (Unix socket, owner-only) and the web API: auth, terminal and event WebSockets
internal/term      PTY bridge between a WebSocket and `exec -it … tmux attach`, with flow control
internal/events    in-memory event hub (ring buffer + sequence numbers, resume with ?since=)
internal/notify    Web Push (RFC 8291 encryption, VAPID) and the notifier that turns events into pushes
internal/watch     repository watcher: `git ls-remote` on each project's remote, news as events (off by default)
internal/update    Settings → Updates and `brine update`: from a release or from source, restart in place
internal/web       embedded UI bundle (built from ui/), CSP and cache headers
scripts/           get-release.sh (install a release), get.sh / install.sh (from source), dist.sh (release tarballs)
image/             brine-base Dockerfile, tmux.conf, and the CLIs' system settings (hooks)
ui/                the web UI (Vite, React, Tailwind, xterm.js), embedded into the binary
desktop/           the desktop app (Electron: window and menu bar icon)
docs/              design notes and the UI mockups
```

## Rules that the code enforces

- Brine only touches containers that carry its labels **and** whose name it generated
  (`brine-s-<12 hex>`). Cleanup is limited to the daemon's own instance label.
- Containers run as uid 1000 with all capabilities dropped, `no-new-privileges`, a read-only
  root filesystem, and CPU, memory and PID limits. Only the session's clone and home are
  mounted, and runtime sockets can never be mounted.
- Secrets never appear in container argv or env specs (`Spec.Validate` rejects them). They
  reach the CLI only on `brine-launch start`'s (or `brine-launch chat`'s) stdin.
- Brine's chat never calls a model API: each turn runs the official CLI headless
  (`claude -p`, `codex exec`, `gemini -p`) in Brine's machine, with only the Brine MCP
  tools and Brine's own instructions. See [brine-chat.md](docs/brine-chat.md). A local
  conversation (beta) runs `claude -p` too, against the `/llm/` proxy below; Brine's machine
  may name any model readied for local use (`*-brine-32k`), and nothing else.
- After a container starts, host-side git never runs inside a session clone, because the
  agent controls that clone's config.
- A project's Files screen edits its own working copy, never a session's clone; its sends go
  through the gitleaks scan, and the project's `.env` files reach a session only through its
  container, with paths checked with `realpath` there; see [files-tab.md](docs/files-tab.md).
- Local AI (beta): a session never gets the model server's address. Its CLI talks to
  Brine's `/llm/` proxy (on the MCP endpoint) with a token for that one session (an HMAC of
  its id, sent on stdin), which works only while the session is running with a local
  model. The proxy forwards only `POST /v1/messages` and `/v1/messages/count_tokens`,
  replaces the model in every request with the session's own, passes no credentials or
  cookies upstream, refuses browsers, and bounds request size and requests in flight.
  Ollama's own API (pull, delete, create…) is never reachable through it. Ollama has no
  authentication, so where a container can reach the host's loopback anyway (Docker Desktop
  and Podman machines on macOS and Windows) it could call Ollama directly; a local session checks for that when it starts and prints a
  warning. Keep Ollama on `127.0.0.1` (its default) and do not set `OLLAMA_HOST=0.0.0.0`.
