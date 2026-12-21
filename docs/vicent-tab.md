# The Vicent tab

Built 2026-12-21. Vicent is Saltbe's creative copilot (screen design, photos, video). Brine
installs it on request, runs it in a container of its own and shows it in a frame, at
`/vicent`. This page is the contract Brine follows and how the pieces fit; Vicent's own code
is not part of this repository.

## Pieces

| Piece                                           | What it does                                                                                                       |
| ----------------------------------------------- | ------------------------------------------------------------------------------------------------------------------ |
| `internal/vicent`                               | Install, update and removal; the container (create, start, pause, recreate); its state and `vicent.status` events. |
| `internal/vicent/fakevicent`                    | A fake Vicent for tests only. Never shipped.                                                                       |
| `internal/update/fetch.go`                      | Release download and SHA-256 check, shared with `brine update`.                                                    |
| `internal/preview/app.go`                       | The two app ports in the preview proxy: grants, headers, frame-ancestors.                                          |
| `cmd/brine-launch/app.go`                       | `brine-launch app start\|status\|stop --name vicent`: runs `vicent up` in tmux, writes the secret file.            |
| `internal/api/vicent.go`                        | `/api/v1/vicent…` (status, install, cancel, start, restart, link, remove, menu).                                   |
| `ui/src/components/vicent.tsx`, `lib/vicent.ts` | Menu item, presentation, states, the frame kept across tabs, the card in Settings → Storage.                       |
| `internal/session/bridge*.go`                   | The bridge's session side: snapshot, settings, stills, fetch, review, apply; all in the session's container.       |
| `internal/vicent/bridge.go`, `tunnel.go`        | The bridge: links, open, review, accept, undo, the tunnel; `fakebridge` is a fake of Vicent's `/api/brine`.        |
| `internal/orch/vicent.go`                       | The agent's and MCP's `vicent_*` tools.                                                                            |
| `ui/src/components/bridge.tsx`, `lib/bridge.ts` | Open in Vicent, its questions and steps, the review, the copy's bar.                                               |

## Install

Nothing is downloaded, created or started before someone clicks **Install Vicent**. Only the
owner and devices with full access can install, update or remove it; view-only devices see
the presentation without the button.

1. The latest release of `saltbe-dev/vicent` comes from GitHub's API over HTTPS. While the
   repository is private, Brine asks through the GitHub account connected in Brine, in a
   throwaway container (the same path `brine update` uses): the token goes only to GitHub's
   API, never to a download's redirect, a log or the browser. With no release it can reach,
   the page says **Coming soon**.
2. It downloads `vicent_<version>_linux_<amd64|arm64>.tar.gz` (the computer's CPU; the
   version without the tag's "v": tag `v0.1.0` → `vicent_0.1.0_linux_amd64.tar.gz`) and
   `SHA256SUMS`, checks the archive's SHA-256, and extracts into a temporary folder next to
   the app. Paths that are absolute, climb out, are links or special files are refused;
   `vicent` must be a 64-bit Linux executable for that CPU. Limits: 1 GiB archive, 512 MiB a
   file.
3. Each file at the archive's root is renamed into `<data>/apps/vicent/` (`vicent`, `VERSION`, and `ffmpeg`,
   `ffprobe` when the release has them). A cut download, a wrong checksum or **Cancel** leave
   no half files; leftovers of a stopped Brine are removed at start.
4. Progress is real (bytes, events), the job goes on when the tab is left, and Vicent opens
   when it ends.

`BRINE_VICENT_BIN` (a Linux binary) or an existing `<data>/apps/vicent/vicent` skip the
presentation. Updates are offered in Settings → Storage and never applied on their own.

## The container

- One per Brine, named `brine-a-<12 hex>` with the `dev.saltbe.brine.app=vicent` label. It is
  not a session: it is not listed or counted, and session clean-up leaves it alone. It has
  the hardening, memory and process limits of sessions, and needs 1 GiB of free memory to
  start.
- `<data>/apps/vicent/home` is its home (`/home/brine`); projects live in
  `/home/brine/vicent`. The binary, `ffmpeg` and `ffprobe` are mounted read-only in
  `/opt/vicent/bin`, which is put first on `PATH`. Without them Vicent works, without video.
- It uses the Claude account connected in Brine (the same mounts and token as a Claude
  session). Without one the tab offers **Open Accounts**.
- `brine-launch app start` runs `vicent up` with `VICENT_EMBEDDED=1`,
  `VICENT_DATA_DIR=/home/brine/vicent`, `VICENT_LISTEN=127.0.0.1:7633`,
  `VICENT_PREVIEW_LISTEN=127.0.0.1:7634`, `VICENT_EMBED_SECRET_FILE`, and the image's
  headless Chrome for exports (PDF, PNG, PowerPoint):
  `VICENT_BROWSER=/opt/chrome-headless-shell/chrome` (the wrapper that finds its libraries;
  the binary alone fails on `libgbm.so.1`) and `VICENT_BROWSER_NO_SANDBOX=1`, as for
  brine-browser-mcp: the container is the sandbox.
- The secret is new for every start and restart. It reaches the container on
  brine-launch's stdin, never in the container's configuration (`inspect`), an argument or
  an environment variable, and becomes a new 0600 file in `/tmp/brine-app` (the container's
  tmpfs, a 0700 folder of Vicent's own user). Vicent reads it when it starts and deletes it
  before it opens a port or runs any project code. Brine keeps its copy outside the
  container, in `<data>/apps/vicent/run/embed.secret` (0600), so a Brine restart finds the
  same run; it never needs the file in the container again.
- It pauses after 15 idle minutes and resumes when the tab opens, never while Vicent is at
  work: `GET /healthz` answers `{"ok":true,"busy":bool}`, and `busy` decides. A Vicent that
  does not send `busy` is judged from outside: no `claude`, `ffmpeg` or `ffprobe` process
  and under 5% CPU; when that cannot be read, it is busy. It
  survives Brine restarts and `brine update`; after an update it is recreated (with the
  same home) once it is idle.
- While it is in use (a request open, or used in the last 15 minutes) Brine checks
  `/healthz` every 3 seconds. Two misses in a row (its container removed or stopped, or
  Vicent gone) make it "stopped responding": an open tab shows **Restart Vicent** within
  seconds, and after the restart opens a new frame where it was.

## The proxy

Two ports of the preview proxy, `--vicent-ports` (default 7436, and 7437 for frames; `off`
turns the tab off). They listen on 127.0.0.1, the local network and Tailscale (HTTPS there),
never through Cloudflare Tunnel, which publishes one address: the tab says so.

- A one-minute link from `POST /api/v1/vicent/link` opens both ports for that device, with
  the cookies of each port's origin. Revoking the device closes both at once.
- Every `X-Vicent-*` header from the browser is removed. Brine sets `X-Vicent-Parent-Origin`
  (Brine's address), `X-Vicent-UI-Origin`, `X-Vicent-Preview-Origin`, and
  `X-Vicent-Embed: <secret>` on the interface port only, never on frames. Host is
  `127.0.0.1:7633` or `:7634`; `Forwarded` and `X-Forwarded-*` are dropped; Brine's cookies
  never pass.
- Answers may be framed only by Brine (interface) or by the interface inside Brine (frames):
  `frame-ancestors <Brine>` on the interface port, `frame-ancestors <interface> <Brine>` on
  the frames port, since the browser checks every page around a frame, not only its
  parent. Vicent's own headers must say the same. `X-Frame-Options` is removed. Messages
  from Brine's own pages still go to the parent alone.
- The interface port takes only requests with `Sec-Fetch-Site: same-origin` (and, with an
  `Origin`, its own), so a project's page on the frames port, which is the same site, cannot
  reach it, not even with a navigation or an image. The one exception is Brine's frame
  opening the one-time link at `/__brine/enter`, which then moves on from the interface's
  own origin. WebSocket handshakes there need the interface's own `Origin` (and
  `same-origin` when they carry `Sec-Fetch-Site`); SSE is a request like the others.
- Browsers send `Sec-Fetch-Site` only in secure contexts (HTTPS, loopback). There its
  absence is refused. On plain HTTP elsewhere (`http://192.168.x.x`) `Origin` decides:
  `GET` and `HEAD` pass without one or with the interface's own; changes and WebSockets
  need the interface's own.
- The frames port takes its own origin, the interface's, and same-site requests without an
  `Origin` (a frame's navigation carries none); never another host.
- SSE, WebSocket, Range and large uploads pass as they are.

## The tab

- The frame (`allow`: clipboard, fullscreen, `web-share` for "Save to this phone") is mounted once and kept above the pages: switching tabs hides it without a
  reload. Brine's address carries the path inside Vicent (`/vicent/projects/p-1`), so reload,
  back and forward work. Messages are only `{vicent:"ready"}`, `{vicent:"route", path}` from
  Vicent, checked against the frame's window and origin, and `{brine:"route", path}` to it.
  Brine's own pages shown in the frame (a link that expired, Vicent starting or not
  answering) also post `{brinePreview:{state}}` to Brine, as they do in a session's preview:
  Brine's channel with itself, not Vicent's, and only a hint to refresh the link or the
  state.
- States: preparing (first time), resuming, no Claude account, not enough memory, stopped
  responding (**Restart Vicent**), old session image, view-only device, unavailable address.
- Settings → Storage shows its sizes and version, **Update**, **Remove the app** (projects
  stay) and **Remove the app and its projects** (confirmed), and whether it is in the menu.
  The presentation also has **Hide Vicent from the menu**.

## ffmpeg

Not added to the session image. Measured on its Debian base: `apt install
--no-install-recommends ffmpeg` adds 134 packages, about 389 MB installed (116 MB
download), for every user. Static builds of `ffmpeg` and `ffprobe` are about 80 MB each (a
42 MB archive, GPLv3). So they travel with Vicent's release, if it ships them, and are mounted
only in its container: nothing for users without Vicent, and the release that distributes
them carries their license.

## The bridge: a session's site in Vicent, and back

Contract v1 and v1.1 ("a screen always opens"), built on both sides. From a session's preview,
**Open in Vicent** opens the site's screens in Vicent on a **copy**; **Send to Brine** brings
the changes back through **Review changes from Vicent**, and nothing enters the session before
**Bring into session**. Not for view-only devices: the API refuses them, reads included.

### Code crossing

- Every git command runs in the session's own container, with `core.fsmonitor=false` and
  `core.hooksPath=/dev/null`; Brine never runs git or project code on this computer, and never
  writes into Vicent's home. Bundles go over HTTP to Vicent's port 7633 with `X-Vicent-Embed`,
  through the container (`preview.Service.DialApp`). The proxy answers 404 to a browser asking
  for `/api/brine` however it is spelled.
- **Out:** a commit without parents of the work tree as it is (tracked, changed and new files
  git does not ignore), built in a throwaway index and kept at `refs/brine/vicent/<link>/base`:
  the session's index, branch, stash and files do not move. `.env`, `.env.*` and `.envrc` never
  go, even when tracked (`.env.example`, `.sample`, `.template`, `.dist`, `.defaults` do);
  their names are told in `missing`. Symlinks go as links. Cap: 100 MB of bundle.
- `link` is `sha256(instance, session id, app folder)`, 24 hex. The app folder is the working
  directory of the preview port's server (`brine-launch ports` reports it).
- **Back:** `base..head` is fetched into `refs/brine/vicent/<link>/theirs` only if head
  descends from the base. A new `vicent.json`, `.vicent/` or `.env*` from Vicent is left out.
  The review is the diff of base..theirs, and the three-way merge against the work tree as it
  is now (`git merge-tree`). With a conflict nothing changes; the review lists the files and
  offers **Ask the agent to merge**, which tells the session's CLI the two commit ids and the
  file names, never content.
- **Accept:** waits while the session's agent works (says so). The files change in place
  (`read-tree -m -u`, which refuses to overwrite a file changed meanwhile) and one commit on
  the session's branch (made with `commit-tree`: no hooks) holds the files that changed, as
  they are after the merge; the rest of the work stays as it was, staged or not. Then Vicent
  hears `returned {head}` (retried later if it cannot be reached). **Undo** is the same merge
  backwards, as a new commit; the session's later work stays.
- Opening again the same session and app reuses the project; with unsent changes Brine asks
  first (Open Vicent, or Replace with the session's code).

### A screen always opens (v1.1)

1. **The tunnel.** After a copy opens, Brine's server opens a WebSocket to
   `GET /api/brine/projects/{id}/tunnel` (Vicent never dials Brine). Frames, as Brine built
   them: text `{"ports":[…]}` from Brine at the start and on every change; binary
   `kind(1) stream(4, big-endian, chosen by Vicent) payload`: `1` open (2-byte port, Vicent →
   Brine), `2` data (≤ 32 KiB), `3` close (either side). Brine dials only listed ports, only
   in that session's container (`brine-launch dial`); the dev server's own port, 7633 and 7634
   are never listed. At most 64 streams, 5 idle minutes each; a stream that does not drain is
   closed. The tunnel checks the list, the session and the link every 5 s, ends when the
   session stops, the link moves on, or Vicent closes it normally (the project closed), and
   never wakes Vicent. A session that is off is resumed when the person asks; when its server
   is not running, the copy's bar offers **Start the session's server** (its agent is asked).
2. **The app's settings.** When the app's folder has `.env`, `.env.development`, `.env.local`
   or `.env.development.local`, Open asks once per session and app, with file and variable
   names only. On yes, the values are read in the session's container each time the tunnel
   comes up and sent to `POST /api/brine/projects/{id}/env {vars}`; Brine stores only the
   answer, never the values, and never puts them in a log, event, audit entry or error. The
   bar's **Stop using the app's settings** sends `{vars:{}}`. A no still opens the screen.
3. Vicent repairs its copy in a preview-only layer (Vicent's side).
4. **Stills.** When the session's server answers, Brine takes a picture of each screen (at most 5) with the image's headless Chrome in the session's container and sends part `stills`: a
   zip of `<n>.png` and `paths.json` (`{"0.png":"/login"}`), 20 MB at most. A failure only
   leaves them out.

### By conversation

`vicent_open`, `vicent_add_screen`, `vicent_ask`, `vicent_status`, `vicent_look` (answers with
the PNG), `vicent_cancel` follow the autonomy rules and are audited. `vicent_propose` only
prepares the review and notifies full-access devices: nothing is applied, in every mode.

Audit actions: `open_in_vicent`, `review_from_vicent`, `accept_from_vicent`,
`undo_from_vicent`, `vicent_to_agent`, `vicent_settings` (yes/no), `vicent_start_server`, and
the tools' own.
