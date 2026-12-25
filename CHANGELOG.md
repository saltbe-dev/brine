# Changelog

Brine's notable changes. Versions are tagged when a release is made; until then the next
version is listed as unreleased.

## 0.13.7 (unreleased)

- **A fuller terminal.** Find in it (⌘F, or Ctrl+Shift+F) with every match lit, or search everything a
  session printed, not only the screen. Bigger and smaller text (⌘+, ⌘−, ⌘0, or A−/A+ below it) without
  reconnecting. A command palette (⌘⇧P, or Commands): find, copy everything, clear, interrupt, a new tab,
  common git commands, and commands you save. The GPU draws it (WebGL) when the browser can.
- **Brine's own machine is no longer a session of yours.** The "brine" card (Shell · brine-agent) left the
  session lists, the counts and `brine session ls` (`--all` shows it), stops counting against the cap on
  active sessions, and cannot be paused, stopped or deleted. Its shell stays in Ask Brine's Shell tab.

## 0.13.6 (2026-12-25)

- **Ask Brine has a Tools menu.** Beside the attach button: Search the web (the chat's CLI gets
  its web tools for that message and gives its links), Think longer, Deep research (several
  searches, then a report with sources), Start a session and Design in Vicent. The picks show
  on the message. Brine's machine is recreated once for it (launcher protocol 5).
- **New mascots.** Chip is a green chip and Gunter a blue penguin with a shield, both moving as
  in Saltbe's animations: Gunter's shield sends a ripple, goes away while it spreads its wings,
  and comes back to stop a spark. Still with reduced motion.

## 0.13.5 (2026-12-25)

- **Brine updates itself.** The check every 6 hours used to only say a new version was ready;
  it now installs it and restarts, as Settings → Updates said. Sessions keep running. Turn it
  off in Settings → Updates ("Install updates on their own") to update by hand. A Brine older
  than this one still needs one update by hand to get here.

## 0.13.4 (2026-12-24)

- **Gunter starts again on Podman when Brine runs as root.** Since 0.13.2 its container failed
  with "crun: write: No space left on device": Podman copied the image's `/root` into the small
  folder laid over it. The disk was never full.

## 0.13.3 (2026-12-24)

- **A missing session image says so.** A banner names the image and points to `brine doctor`,
  and creating a session, Gunter, the Claude sign-in and Ask Brine show that one message
  instead of a raw container error. The sign-in no longer goes back to the start without a
  word. The README says building the image needs buildx, or how to pull the published one,
  and `brine doctor` warns when Colima cannot reach the data folder or a project.
- **Ask Brine without an AI account** says none is connected and links to Settings →
  Accounts, and no longer shows its machine as waiting for you.
- **Tasks on a project that is not on GitHub** can be approved: "Merge here" merges the task
  into the branch checked out in the project's folder. The New task dialog says so.
- **Memory.** Claude Code sessions save notes in Brine's memory (or Chip's) instead of their
  own memory folder. Settings → Memory says how it relates to Chip.
- **Fixes.** Brine's internal agent project no longer shows as one of yours; a session card's
  title opens it; task summaries and Gunter fixes show as formatted text; Gunter's merge names
  the branch and its "unreachable" mark is a red dot; Gunter's project list keeps up; no "Open
  in Vicent" while Vicent is not available; no useless pairing QR when Brine is only reachable
  from this computer; the preview toolbar stays on one line; Settings → Updates is translated.

## 0.13.2 (2026-12-23)

- **Gunter audits when Brine runs as root.** They failed with "permission denied": the projects
  are in `/root`, which Gunter's container could not enter.
- **Gunter's reports.** An audit now shows its grade, every problem with why it matters and how
  to fix it, and what was checked, and downloads as a file. Vendor reports open too.
- **Gunter's page before installing** says what it does, and shows the install as it goes.

## 0.13.1 (2026-12-23)

- **Podman 6.** Brine could not list its containers there ("cannot index slice/array with type
  string"), so Vicent and Gunter did not start and sessions were not checked after a restart.
  Podman 4 and 5 work as before.

## 0.13.0 (2026-12-23)

- **Gunter tab.** Gunter, Saltbe's MCP firewall and security audits, can run in a container
  of its own, turned on per project. MCP servers added in the tab reach sessions only through
  it; off, sessions are as before; on and down, those servers are denied. Its held calls show
  in Brine's approvals, its fixes run as Brine sessions and wait for you before any merge or
  push. Installs [Gunter](https://github.com/saltbe-dev/gunter) 0.1.0, open source like Brine.
  Its pentests and scheduled audits do not run through Brine yet. See
  [docs/gunter-tab.md](docs/gunter-tab.md).

## 0.12.0 (2026-12-23)

- **GitHub: pushing workflows.** Brine's GitHub sign-in now asks for the `workflow` permission
  too. Without it GitHub refused any push that changed `.github/workflows`, and Brine's agent
  worked around it by moving the workflow files away. Reconnect GitHub in Settings → Accounts
  once to get the permission; until then such a push says so plainly, and says not to move the
  workflows.
- **Brine's agent updates projects from GitHub.** The new `update_project` tool brings a
  project's folder up to date with its repository through Brine's GitHub sign-in, private
  repositories included, as the Update button does. Before, the agent tried `git fetch` on the
  computer, whose git has no GitHub credentials.

## 0.11.0 (2026-12-22)

- **30 days to export after Chip ends.** When the Saltbe account loses Chip, Chip lets it
  export its notes for 30 days, and Brine follows: sessions stop using Chip at once, the Chip
  tab still shows Chip's screens, read only, with until when and a link to subscribe again,
  and the Chip card says so too. With Chip (not Chip Cloud), Brine keeps the vault connected,
  read only, so the notes can be exported; after the 30 days it stops for good, and the sealed
  notes stay on this computer. See [docs/chip.md](docs/chip.md).

## 0.10.1 (2026-12-22)

- **Calling Chip is seen.** Calls to Chip are often quicker than the chat can draw them, so
  the mascot rarely showed. A call keeps Calling Chip on screen for a moment at least, then
  Chip's mascot rests and says what Chip did ("Chip searched the notes", "Chip kept a note").

## 0.10.0 (2026-12-22)

- **Sessions use Chip's memory.** Coding sessions never had the memory tools: only Brine's
  agent reached Brine's MCP endpoint. Now every session's CLI (Claude Code, Codex, Gemini
  CLI, Antigravity, local) reaches the memory tools, and only those, for its own project,
  with a token of its own; while Chip is on they are Chip's. The project's brief goes in the
  CLI's instructions as it starts, so agents search the notes instead of reading the code
  again. Sessions created before this update get it once their container is made again.
  Rootless Podman with slirp4netns: no memory in sessions. See [docs/chip.md](docs/chip.md).
- **The Chip tab.** **Chip**, right under Vicent in the menu, shows Chip's own screens inside
  Brine, in a frame (nothing opens in another window), with its mascot idling in the menu.
  While Chip is on, Brine's own Memory leaves the menu: Chip is the memory.
  While Chip is not used, the tab shows what it does and a button to use it. Settings' Open
  Chip goes there too.
- **Brine's chat looks as it did in 0.8.2.** Brine's white cube is back, glowing while it
  works, and Brine's own tool calls show the running card and the working dots again. Only
  Chip's memory tools, while Chip is on, show **Calling Chip** with Chip's mascot.
- **Chip: Brine's own agent could not write to a project's notes.** Chip answered "no project"
  for a project no session had used with Chip yet: Brine now registers the project with Chip
  first, as sessions do.
- **The memory tools say Chip.** While Chip is on, the memory tools and Brine's instructions
  say the notes are in Chip, so the agent no longer calls them Brine's memory.

## 0.9.0 (2026-12-22)

- **Calling Brine, Calling Chip.** While a tool runs, Brine's chat shows who it calls:
  Brine's mascot, or Chip's for the memory tools while Chip is on, with three waving dots.
  The chevron opens the call's details. With reduced motion the mascots and dots stay still.
  The mascot stands where Brine's avatar was. Chip's mascot also marks the Chip card in
  Settings.
- **Chip's vault protocol version.** Brine sends the protocol version its vault speaks. When
  Chip's server is older than that, the Chip card says it will work after Chip's update,
  and Brine tries again an hour later instead of in a loop.
- **Brine keeps Chip's notes.** With Chip (not Chip Cloud), Brine is the vault: it keeps
  the account's notes on this computer, sealed by Chip's server, so `chip-vault` is not
  needed. Brine never has the key and cannot read them. See [docs/chip.md](docs/chip.md).
- **Chip** (optional). With Chip on the Saltbe account, Settings → Saltbe account → **Use
  Chip** makes Chip, Saltbe's memory for agents, the memory of new sessions instead of
  Brine's own: the memory tools keep their names, task notes and the brief come from Chip, and
  Brine's own notes stay on this computer, untouched. Turning it on signs in to Saltbe again
  for the `chip` scope, asked for only then. A card shows whether Chip answers and whether
  the person's `chip-vault` is online; when it is not, sessions go without memory rather than
  writing to Brine's. `BRINE_CHIP_URL` points at another Chip server, or `off`. See
  [docs/chip.md](docs/chip.md).

## 0.8.2 (2026-12-22)

- **Project files.** Each project has a **Files** screen (`/p/<project>/files`, in the
  sidebar and on the project's page) that edits the project's main by hand: a tree and an
  editor with highlighting and **Ctrl+S**/**⌘S**. Edits form a draft (**N changes not sent**)
  that survives closing the page. **Ask for main** shows the diff per file and a commit
  message; sending commits in your name, scans for secrets with gitleaks and pushes to main.
  If main moved, its commits are brought in first and conflicts are resolved on the screen;
  if main is protected, the draft goes as a branch with a pull request. Open sessions then
  offer to bring the new main in, without changing by themselves. `.env` files stay out of
  git: Brine keeps them for the project, encrypted, gives each new session a copy and can
  apply them to open sessions. View-only devices read but do not edit, and never see the
  `.env` files. See [files-tab.md](docs/files-tab.md).

## 0.8.1 (2026-12-21)

- **Open in Vicent** leaves dependencies and build output out both ways, whatever the
  project's `.gitignore` says: `node_modules/`, `.vite/`, `.next/`, `.nuxt/`, `.svelte-kit/`,
  `.astro/`, `dist/`, `build/`, `.turbo/`, `.cache/`, `.parcel-cache/` and `coverage/`, at any
  depth, no longer go to Vicent, and Vicent's changes there are not reviewed, counted or
  brought into the session. A project without a `.gitignore` sent its whole `node_modules`,
  and a Vite cache file came back as a change.
- **Copy buttons work over plain HTTP.** The chat's code blocks, the project folder, the
  sign-in code, the Tailscale address, the selection in a sign-in terminal and the menus' Copy
  branch name and Copy attach command now copy where the browser gives no clipboard API
  (Brine opened from another computer). They say **Copied** only when it worked, and **Not
  copied** with a short hint when the browser refuses. Paths and code in a line of the chat
  copy with a click; selecting text in them still just selects.

## 0.8.0 (2026-12-21)

- **Open in Vicent.** A session's preview has **Open in Vicent**: the site's screens open in
  Vicent's canvas on a copy of the session's code (uncommitted work included; ignored and
  `.env` files never go), starting with the page the preview shows. Redesign there, then
  **Send to Brine**: **Review changes from Vicent** shows the files and their diff, and
  nothing enters the session before **Bring into session**, which makes one commit on the
  session's branch and can be undone. If the session changed the same lines meanwhile,
  nothing is applied and the review offers **Ask the agent to merge**. A screen always opens:
  the copy reaches the session's own servers (API, database) through a tunnel to that session
  only, can use the app's `.env` settings if you say yes (asked once, names only; never saved
  by Vicent and never in Brine's logs), and shows a still of the page while it gets ready.
  Brine's agent and MCP clients get tools for the same, so "send the login screen to Vicent
  and make it more modern" works by conversation; bringing changes back always stops at your
  review. Not for view-only devices. Vicent is still in private preview, so for now its parts
  of this release reach only the accounts that can install it.
- **Brine's chat works through every connected account.** With Codex, Brine answered but could
  not do anything: Codex refused each of Brine's tools ("MCP tool call requires approval, but
  approval policy is never"). Now it uses them as Claude Code does, under the same autonomy
  mode and approvals. An **Antigravity** account can run the chat too; it could be connected
  before, but not chosen.
- **When an account reaches its usage limit, Brine asks what to go on with.** The reply says
  which CLI stopped and when it works again, with a button for each other connected account
  (or a local model). The one you choose gets the conversation, with what Brine had already
  done, and carries on from where the work stopped. Devices with notifications on get a push.
  New conversations start on an account that is not at its limit. This is for Brine's own
  chat: a coding session that reaches a limit still stays with its CLI.
- **Vicent works with every connected account**, not only Claude's: Codex, Gemini CLI and
  Antigravity reach it as they reach a session, and Vicent is told which are connected, which
  are at their limit and their models, so you choose there. Connecting or removing an account
  while Vicent runs takes effect once it is idle, without losing anything.
- **Give Vicent a repository to read.** When Vicent asks for one, Brine shows its projects and
  your GitHub repositories (Vicent never sees the list); the one you pick reaches that Vicent
  project as its latest commit's files, without `.env` files or keys, and can be refreshed or
  removed. Brine's agent can do the same when you name the repository. Not for view-only
  devices.
- **The Vicent tab after a restart or a restore.** The tunnel to the session comes back at
  once when Vicent starts again or a deleted project is restored, opening a screen waits for
  it briefly, every screen of the project gets a picture (taken with your preview's own
  login, fresh at each open; a page whose build is broken gets none rather than a picture of
  the error), Vicent can ask the app's settings question again, the copy's bar says
  "Connected" as soon as the tunnel is back, and a refusal of the account list is no longer
  retried every few seconds.
- **Claude Code with an API key at its rate limit** gets the same choice. It used to end, after
  minutes of Claude Code's own retries, with only "Request rejected (429)"; while it retries,
  the reply now says it is at its rate limit and trying again.
- These need the session image of this version; Brine replaces its machine by itself after the
  update.

## 0.7.0 (2026-12-21)

- **Vicent.** A new **Vicent** tab brings Saltbe's creative copilot (screen design, photos and
  video, by talking and pointing) into Brine, on a computer or a phone. Nothing is downloaded
  until you click **Install Vicent**: Brine then downloads it from GitHub, checks it, and runs
  it isolated in a container of its own that uses the Claude account connected in Brine. It
  pauses when idle and comes back where you left it. Update or remove it (with or without its
  projects) in **Settings → Storage**, where you can also hide it from the menu. It works on
  this computer, the local network and Tailscale, not through Cloudflare Tunnel. See
  docs/vicent-tab.md. Vicent itself is still in private preview: until its first public release
  the tab introduces it and says **Coming soon**.

## 0.6.1 (2026-12-18)

- **Select in the preview** no longer scrambles the page after a move is sent: a move is shown as a copy over the page and the page is left to its framework, so after the agent's change it shows exactly the new order without a reload (with "Waiting for the agent" until then), and the outline follows an element that changes size or place.

## 0.6.0 (2026-12-17)

- **Select in the preview.** Turn on **Select** in the preview, click an element of the page and say
  what should change, or drag an element to another place (on a phone, hold it first): Brine
  sends the session's agent a request that points at that element, its component and its
  styles. Nothing is sent until you click **Send**, and a move can be undone first.
- The preview works when Brine is opened over Tailscale with HTTPS. It said "The preview is not
  available at this address", because the address there has no port number and Brine read it
  as empty.

## 0.5.1 (2026-12-16)

- **French and Spanish.** Brine's screens come in French and Spanish too: choose **Français**
  or **Español** in **Settings → Theme and language**, or leave it on Automatic and Brine
  follows the browser. A preview opened in its own tab speaks them as well. Each device
  downloads only the texts of its own language, and shows English if they cannot load.
- On a phone, the settings with a list (days in the trash, how often to look for commits) keep
  their text readable: the list goes below it.
- The list of sessions shows at once, instead of waiting about two seconds for the CPU and
  memory of each container; those fill in after it.
- Brine's machine (the shell and chat of the Brine agent) no longer breaks for good when you
  leave the page while it is first being made. One that is already broken repairs itself when
  you open it or press Start.
- When Docker refuses a container, the session shows Docker's reason, not "Run 'docker run
  --help' for more information".

## 0.5.0 (2026-12-16)

- **Connect a CLI on another computer without SSH.** Claude Code, Codex or Gemini CLI on
  another computer add Brine by its HTTPS address (Tailscale or a Cloudflare Tunnel) with one
  line from **Settings → Brine agent** or `brine mcp`, and sign in through the browser: the
  page shows a two-digit number, and devices with full access get a push and a prompt with
  three numbers. The right one lets it in, a wrong one denies it; `brine mcp approve` works on
  this computer. Settings lists the connected computers with their last use and removes them
  at once (`brine mcp connections`, `brine mcp disconnect`). It is OAuth 2.1 as the MCP spec
  asks (PKCE, dynamic registration, loopback redirects only), its tokens open `/mcp` and
  nothing else, and view-only devices can neither see nor approve a request. The SSH line,
  which never worked through Brine's own Tailscale node, is gone from Settings; SSH is still
  documented as an alternative.
- **Preview a session's web server next to its terminal.** A **Preview** tab shows the site
  of a dev server running in the session (Vite, Next.js, anything on HTTP), with hot reload,
  WebSockets and server-sent events. Choose the port when several listen, switch between
  phone and desktop width, reload, or open it in a new tab. When there is nothing to show
  (no server yet, a server still starting, a paused session, a restarting container, a site
  that refuses to be framed, a session from an older image) the tab says what to do and
  retries by itself; the terminal is never affected.
- Each session's site gets an origin of its own, a port from 7440 up (`--preview-ports`
  sets the first, `off` disables it), on this computer, the local network and Tailscale
  (with HTTPS when the tailnet has it). Not through Cloudflare Tunnel, which publishes a
  single address for Brine; the tab says so. Nothing is published from the container:
  every connection goes through the runtime's `exec`.
- A preview opens only through a one-minute, single-use link bound to the session, the port
  and the device. Brine's sign-in cookie alone never opens one, one session's site cannot
  reach another's preview or Brine's API, the site never sees Brine's cookies and cannot
  set them, and a revoked device loses its open previews at once. View-only devices cannot
  open previews unless **Settings** allows it. When a preview port passes to another
  session, the browser storage the previous site left there is cleared.
- A site in the preview gets only the cookies it set itself, not those of other sessions'
  sites or of other services on the same address. Cookies a page makes only with
  `document.cookie` do not reach its server. Browsers keep cookies per host, not per port,
  so a site can still fill the host with cookies until older ones are dropped, Brine's
  sign-in among them; over HTTPS (Tailscale) Brine's cookie is the last to go.

## 0.4.3 (2026-12-16)

- **New sessions start from the remote's latest code** when the project's folder is on the
  default branch and only behind it, without pressing Update. The folder itself does not
  move. A folder on another branch, or with commits of its own, is still where its sessions
  start. Brine waits 5 seconds at most for the remote; offline, sessions start from what was
  fetched before.

## 0.4.2 (2026-12-16)

- **Create a GitHub repository from Brine**: **New repository** where you pick a GitHub
  repository, **Add project → New on GitHub**, or `brine project create NAME`. Choose which
  connected account creates it, who owns it (the account or one of its organizations) and
  whether it is private (the default) or public. It starts with a README, is cloned on this
  computer and becomes a project that goes on using that account. View-only devices cannot
  create one, and the audit log records each.
- **A browser in every session.** Claude Code, Codex, Gemini CLI and the Antigravity CLI
  have a headless browser as an MCP server named `browser`: they can open pages, test the web
  app they are building (on its local dev server), take screenshots and read docs. It is
  Playwright MCP driving Chrome's headless-only build (no GTK, no X, no Mesa); the session
  image grows by about 270 MB (120 MB to download). A `browser` server of your own in a CLI's
  settings takes its place. Screenshots go to `/tmp/playwright-mcp`, not into the project. The
  Brine agent's chat does not get it.
- Fixed: files and images attached in Brine's chat failed with
  `flag provided but not defined: -file` when Brine's machine had been created from an
  older session image (the machine outlives updates, and its `brine-launch` comes with the
  image). Brine now checks the machine's launcher (`brine-launch protocol`) and replaces the
  machine when it is too old; if the session image itself is too old, the chat says to
  update or rebuild it.

## 0.4.0 (2026-12-15)

- **Settings → Local AI (beta)**, experimental: install any Ollama model by name (such as
  `qwen3:14b`) with a progress bar, one download at a time and cancellable, see and remove
  the installed ones. Ollama runs on this computer, outside the containers; when it is
  missing the tab says how to install it. Brine calls it only while you use the tab. Every
  change is in the audit log.
- Local AI (beta) recommends models: a short list picked for coding agents (all can call
  tools), each marked **Runs well**, **At the limit** or **Doesn't fit** for this computer,
  with an Install button. Typing any model name shows the same estimate before downloading.
  The estimate counts the weights and a 32K context, read from the model's registry; on a
  Mac only the share of memory macOS gives the GPU counts.
- Local AI (beta) knows this computer: the estimates use the real hardware (CPU, memory,
  GPUs and how Ollama would run them), the hardware card shows what Brine found, with its
  warnings and a **Detect again** button, and `brine doctor` has a Local AI section.
- **Local (beta) sessions**, experimental: Claude Code with a model from Ollama instead of
  Claude. Pick an installed model in the new-session dialog (only models that can call
  tools are offered) or run `brine session new --cli local --model qwen3:14b`. Every local
  session gets a 32K context. The session never sees Ollama: it talks to Brine's `/llm/`
  proxy with a token for that session only, which forwards just the Messages API, always
  with the session's model, and stops working when the session ends. Needs Ollama 0.14 or
  later.
- With rootless Podman (what the installers set up, also inside WSL), Brine's own machine and
  local sessions reach Brine through a socket mounted into their container. Brine's machine
  no longer gets access to every program listening on the computer's localhost.
- Local sessions and local chat are refused where that socket cannot be used (SELinux in
  enforcing mode).
- **Brine's chat on a local model** (beta, experimental): pick **Local (beta)** and a model
  for a new conversation. A warning says the answers are much worse than Claude's.
- **Other runtimes (beta)**: give Settings → Local AI the address of LM Studio or
  llama.cpp's `llama-server` to see its models. List only; sessions and the chat use
  Ollama.
- **Several GitHub accounts**: connect more than one under Settings → Accounts → GitHub (or
  `brine accounts add github`), pick the default, and choose another for a project in its
  settings. Repositories are listed and cloned per account, and a cloned project keeps using
  the account it came from. When a project's account is disconnected, its pushes and updates
  stop with an error instead of going out under another account.
- **Settings → Saltbe account** lists what signing in unlocks, and what is still to come.

## 0.3.4 (2026-12-15)

- Subtle motion: pages, lists and the chat fade and slide in. Off when the system asks for
  reduced motion.
- **Settings → Brine agent** writes the SSH line for another computer with the account Brine
  runs as and the address you opened Brine with (a Tailscale name or an IP), instead of
  `you@server`. It keeps the placeholder on localhost and on a Cloudflare Tunnel, which SSH
  cannot use.
- The Windows installer (`get.ps1`) installs the published release instead of building Brine
  from source: no Go, Node or pnpm, and minutes faster. It installs only what is missing (git,
  curl, rootless Podman), waits for Ubuntu's automatic updates instead of failing, and fixes
  a Podman that forwards to Podman Desktop. `BRINE_FROM_SOURCE=1` keeps the old way.
- `brine doctor` says when Podman only forwards to Podman Desktop's machine on Windows (or
  another remote service): its containers cannot see the computer's folders, so the GitHub
  sign-in and sessions failed without a clear reason. It shows the fix.

## 0.3.3 (2026-12-14)

- Brine's repository moved to [saltbe-dev/brine](https://github.com/saltbe-dev/brine), and the
  session image to `ghcr.io/saltbe-dev/brine-base`. Earlier versions find this update through
  GitHub's redirect: there is nothing to change.
- **Brine in Brazilian Portuguese.** Pick the language on the first setup screen or in
  Settings → Theme and language; it starts with your browser's. It is saved per device. The
  `brine` command, server messages and system notifications stay in English for now.
- **Copy and paste work in the terminal.** Ctrl+V pastes, a selection is copied, and code
  with several lines goes in as one block instead of running line by line. Long text no
  longer closes the connection. There are Paste and Attach buttons, and tmux's own menu no
  longer opens on a right click.
- **Attach screenshots and files**, by pasting, dropping or picking them: in Brine's chat and
  in any session's terminal. They are temporary and stay on the computer running Brine until
  the CLI sends them to its model: the chat removes them once it has answered, a session
  after an hour. Brine can hand an attached file to a session. Gemini CLI cannot see images
  in the chat yet.
- **Connecting your own CLI to Brine (MCP) takes one command**: `brine mcp add`. There is no
  token to copy any more, and another computer can connect over SSH. Connections made the old
  way go on working.
- **Update works when the project's folder has commits of its own.** Before, it said to merge
  by hand. Now Brine shows them and offers **Keep both** or **Use the remote's**; when the
  remote already has the same changes, it sorts that out by itself. A backup branch always
  keeps the folder as it was, and a conflict never touches it. In the terminal:
  `brine project update NAME --merge` or `--use-remote`.

## 0.3.2 (2026-12-14)

- **Sign in with Saltbe from any device**, for a Brine on a server: Brine shows a short code
  to confirm on Saltbe's page (OAuth 2.0 Device Authorization Grant, RFC 8628). Before, the
  button only worked in a browser on the computer running Brine. Paired devices that can
  control Brine can now sign in and out; view-only ones cannot.
- **Update a project from its remote**: an Update button on each project, or
  `brine project update NAME`. Fast-forward only; a folder with work of its own is never
  changed. New sessions start from the new code.
- Private GitHub repositories work with the GitHub sign-in connected in Brine, for the
  update and for the new-commit check. Before, the check failed with
  `could not read Username` unless the computer's own git had credentials.
- Old session images (about 2 GB each) are removed after an update. The current and the
  previous version stay, and so does any image that a container still uses. Only images of
  Brine's own releases are touched, never one you built or chose with `BRINE_IMAGE`.
- Claude: **Fable** is in the list of models to start with (Settings → Accounts).
- Settings → Remotes is gone: the new-commit check is under Notifications, and a project
  with new code says so on its page.

## 0.3.1 (2026-12-14)

- **Sign in with Saltbe** is offered in every install (Settings → Saltbe account), using
  `https://auth.saltbe.com`. It stays optional, and Brine does not contact Saltbe until you
  sign in. `BRINE_SALTBE_URL=off` removes the option.
- Fixed: the sign-in did not ask for `offline_access`, so the service gave no refresh token
  and the account could not be renewed after the first few minutes.

## 0.3.0 (2026-12-14)

Highlights:

- **Sign in with your Saltbe account** through the Saltbe auth service (OAuth 2.0 /
  OpenID Connect with PKCE, loopback redirect), over a locked-down connection. See
  [Saltbe account sign-in](#saltbe-account-sign-in).
- **Breaking:** the `/api/v1/saltbe/callback` route was removed. The sign-in callback now
  goes to a one-shot loopback listener on `127.0.0.1`, so the auth service has to accept
  loopback redirects on any port. The issuer must also be exactly `BRINE_SALTBE_URL`, and
  every endpoint must be on the issuer's host.

### Memory (v0.3)

Design: [docs/memory-design.md](docs/memory-design.md).

- Brine remembers what sessions did, decided and fixed: short notes kept per project in
  `memory.db` on this computer, connected to each other (same file, same error, same
  task) and searchable offline.
- MCP tools for every CLI (Claude Code, Codex, Gemini) and for the orchestrator; finished
  and discarded tasks leave a note.
- Secrets are removed before anything is stored, both by pattern and by value (vault
  values, the MCP token and the UI token).
- API under `/api/v1/memory`, the Memory page and Settings → Memory.
- Off by default (`memory.enabled`). Off, no database is opened or created and Brine
  behaves as before.

### Repository watcher (new)

Design: [docs/watch-design.md](docs/watch-design.md).

- Brine can check each project's remote (GitHub) every so often and tell you about new
  commits on the default branch, on the branches your sessions work on, and on branch
  patterns you choose (for example `release/*`). It also reports new and deleted
  followed branches.
- Read only: one `git ls-remote origin` per project. Nothing is fetched, no ref is written,
  and session clones are never opened, so it cannot change a session's work.
- Settings → Remotes, or `PATCH /api/v1/settings {"watch": {...}}`: `enabled`,
  `interval_minutes` (5 to 1440, default 15) and `branches`. `GET /api/v1/watch` shows
  what it saw; `POST /api/v1/watch/check` checks now.
- News goes out as `repo.updated` events. New commits on a project's default branch also
  send a push notification.
- Off by default (`watch.enabled`). Off, it runs no git and contacts no remote.

### Tasks (v0.2)

Design: [docs/tasks-design.md](docs/tasks-design.md).

- Send a task and come back to review it: a scheduler, a diff, approve, ask for changes or
  discard, progress notes, the Tasks UI, API, events, MCP tools and push notifications.
- Merge branches, push to main and release with one approval. New commits are scanned
  with gitleaks before any push.

### Saltbe account sign-in

- Signing in to the (optional) Saltbe account uses OpenID Connect Discovery: Brine reads
  the endpoints from `<BRINE_SALTBE_URL>/.well-known/openid-configuration` instead of
  fixed paths. Google or GitHub is chosen on the service's own sign-in page.
- The browser comes back to a one-shot listener on `127.0.0.1` with a port the system
  picks (RFC 8252), instead of `/api/v1/saltbe/callback` on Brine's own port. **Breaking:**
  that route is gone; the service has to accept loopback redirects on any port.
- Access tokens are checked against the service's JWKS (ES256 only, known `kid`, `iss`,
  `aud` equal to the client id, `exp`).
- Refresh tokens rotate: Brine refreshes one at a time and always keeps the new refresh
  token. Signing out revokes the token at the service and deletes it here.
- `BRINE_SALTBE_CLIENT_ID` sets the client id (default `brine`). Tokens saved by an
  earlier version are refreshed on first use.
- Settings → Saltbe account appears when `BRINE_SALTBE_URL` is set.
- The connection to the auth service is locked down: https only (plain http only on
  `127.0.0.1`, `::1` or `localhost`, with a warning), TLS 1.2 or later with certificate and
  hostname checks that cannot be turned off, no redirects followed, a 20 s timeout and a
  64 KiB limit on every answer. **Breaking:** the issuer in the discovery document must be
  exactly `BRINE_SALTBE_URL` (a trailing slash counts), and every endpoint (JWKS included)
  must be on the issuer's scheme, host and port.
- The loopback listener accepts a single valid callback, then closes; it also closes after
  ten minutes.

### Other changes

- Updates work while the Brine repository is private: when GitHub answers 404, a release
  install reads the release with your GitHub sign-in (Settings → Accounts), in a container
  of its own. The checksum is checked as before.
- The secret scan before a push covers the commits GitHub does not have yet. A finding in
  a commit that is already there no longer blocks every later push.
- Claude: choose the model (sessions start on Opus with a subscription); a turn that ends
  on an API error needs the user.
- Rootful runtimes: root's git can clone repositories owned by uid 1000; the Brine agent
  reaches the MCP endpoint under rootful Podman.
- The audit log records what people do; a trashed session's name is freed.
- Fixed: git config including itself after an in-place update.

## 0.1.4 and earlier

See the [releases](https://github.com/saltbe-dev/brine/releases).
