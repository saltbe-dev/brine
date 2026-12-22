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
- It uses the accounts connected in Brine, of every CLI it works with (see "Accounts and
  models"). Without any the tab offers **Open Accounts**.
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
- States: preparing (first time), resuming, no account, not enough memory, stopped
  responding (**Restart Vicent**), old session image, view-only device, unavailable address.
- Settings → Storage shows its sizes and version, **Update**, **Remove the app** (projects
  stay) and **Remove the app and its projects** (confirmed), and whether it is in the menu.
  The presentation also has **Hide Vicent from the menu**.

## Accounts and models

The person chooses the CLI and its model inside Vicent, among the connected ones.

- Credentials, as for a session, never through the page, a log or a project's dev server:
  - Sign-in folders, always mounted (empty when not signed in): Codex's at
    `/home/brine/.codex`, Antigravity's keyring at `/home/brine/.local/share/keyrings` (agy
    reads it through `brine-keyring`). A sign-in or a removal reaches the running Vicent at
    once.
  - Pasted tokens and keys, on `brine-launch app start`'s stdin, into Vicent's environment:
    `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` (Codex with a key:
    Codex reads it only after `codex login --with-api-key`, in a `CODEX_HOME` of Vicent's
    own, never the mounted folder), `GEMINI_API_KEY` (Gemini CLI's, else Antigravity's).
    Vicent passes them only to the CLIs it runs: never to a project's dev server or its
    page.
  - When those change, Brine starts Vicent again (the process only; the container and its
    projects stay) once Vicent is not at work (`/healthz`) and nobody used it for a minute;
    a paused or stopped Vicent gets them when it next starts. With no account left, Vicent
    stops and the tab asks for one.
- `PUT /api/brine/clis` `{"clis":[{"id","name","connected","limited","resets_at",
"models":[{"id","name"}]}]}`: ids `claude`, `codex`, `gemini`, `antigravity`, always all
  four, in that order. `connected` only once the running Vicent has the credentials;
  `limited` and `resets_at` (unix ms, 0 unknown) as Brine's chat last saw them; models are
  aliases (`default` leaves it to the CLI; Claude Code: `fable`, `opus`, `sonnet`, `haiku`);
  `"cheap": true` marks a CLI's cheap one, for looks and repairs (Claude Code: `haiku`; none
  for the others, whose cheap model Brine does not know).
  Sent when Vicent is ready, after each start of it, and when the list changes (checked every
  5 s, and at once when a chat reply reaches a limit). 404: an older Vicent; not sent again
  until the list changes. Any other refusal (a 400, a 5xx, no answer) is logged once and sent
  again when the list changes or after 3 minutes. No secret is ever in it.

- `{vicentConnect: {cli}}` from Vicent's page (the frame's window and origin; `cli` one of the
  four ids) opens Settings → Accounts at that CLI (`/settings/accounts#codex`). The frame stays
  as it was, so going back finds Vicent where it was.
- `{type: "vicentSettings", project}` from Vicent's page (the frame's window and origin; a
  linked project) shows the app's settings question again; the answer goes to the bar's same
  route (`/settings`), so a yes sends the values through the tunnel, a no sends `{vars:{}}`.
- When the review closes without bringing anything (**Not now**, ✕, Escape), Brine posts
  `{type: "brineReviewClosed", project}` into Vicent's frame, so its page can stop waiting.
- The bar of a copy ("From loja-1 · …") shows only on a linked project's page in the frame,
  not on Vicent's project list.
- A run that stopped at its CLI's usage limit (`run.state` `"limit"`, with `run.cli` and
  `run.resets_at` in unix ms, 0 unknown): `vicent_status` adds `said`, the plain words to tell
  the person, and the copy's bar in the tab says the same with the local time it comes back.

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
  their names are told in `missing`. Dependencies and build output never go either, at any
  depth and whatever `.gitignore` says (Vicent runs its own install): `node_modules/`, `.vite/`,
  `.next/`, `.nuxt/`, `.svelte-kit/`, `.astro/`, `dist/`, `build/`, `.turbo/`, `.cache/`,
  `.parcel-cache/`, `coverage/` (one list, `buildDirs` in `internal/session/bridge.go`). Symlinks go as links. Cap: 100 MB of bundle.
- `link` is `sha256(instance, session id, app folder)`, 24 hex. The app folder is the working
  directory of the preview port's server (`brine-launch ports` reports it).
- **Back:** `base..head` is fetched into `refs/brine/vicent/<link>/theirs` only if head
  descends from the base. A new `vicent.json`, `.vicent/` or `.env*` from Vicent is left out,
  and so is any change under those same dependency and build folders: it is not in the review
  or its file count and never written into the session.
  The review is the diff of base..theirs, and the three-way merge against the work tree as it
  is now (`git merge-tree`). With a conflict nothing changes; the review lists the files and
  offers **Ask the agent to merge**, which tells the session's CLI the two commit ids and the
  file names, never content.
- **Accept:** waits while the session's agent works (says so). The files change in place
  (`read-tree -m -u`, which refuses to overwrite a file changed meanwhile), and one commit on
  the session's branch (made with `commit-tree`: no hooks) holds Vicent's changes only: HEAD
  plus base..theirs, merged in a throwaway index. The session's own uncommitted edits stay
  uncommitted in the work tree, even in the same files (whose index entries become the
  commit's). When Vicent changed lines the session is still editing uncommitted, the two
  cannot be told apart: the review says so beforehand, and accepting leaves everything in the
  work tree with no commit. Then Vicent hears `returned {head}` (retried later if it cannot be
  reached).
- **Undo** is the same merge backwards, as a new commit when the acceptance made one; the
  session's later work stays. Then Vicent hears `POST /api/brine/projects/{id}/undone {head}`
  (retried later if it cannot be reached) and puts its base back to before that acceptance:
  the changes count as unsent again, and can be sent again.
- A review, an acceptance or an undo on a paused or stopped session answers `session-off`;
  the sheet offers **Resume the session** (`?start=1`), as Open does.
- Opening again the same session and app reuses the project; with unsent changes Brine asks
  first (Open Vicent, or Replace with the session's code).

### A screen always opens (v1.1)

1. **The tunnel.** After a copy opens, Brine's server reaches the session's ports for it (see
   "Tunnel frames"). A session that is off is resumed when the person asks; when its server is
   not running, the copy's bar offers **Start the session's server** (its agent is asked).
2. **The app's settings.** When the app's folder has `.env`, `.env.development`, `.env.local`
   or `.env.development.local`, Open asks once per session and app, with file and variable
   names only. On yes, the values are read in the session's container each time the tunnel
   comes up and sent to `POST /api/brine/projects/{id}/env {vars}`; Brine stores only the
   answer, never the values, and never puts them in a log, event, audit entry or error. The
   bar's **Stop using the app's settings** sends `{vars:{}}`. A no still opens the screen.
3. Vicent repairs its copy in a preview-only layer (Vicent's side).
4. **Stills.** When the session's server answers, Brine sends pictures of the screens (see
   "Stills"). A failure only leaves them out.

Open waits for the tunnel up to 10 s (the ports and, on yes, the settings are sent before the
copy's dev server starts where it can), then goes on; the copy's bar says when it comes.

#### Tunnel frames

- Brine's server opens a WebSocket to `GET /api/brine/projects/{id}/tunnel` on 7633, with
  `X-Vicent-Embed` and Host `127.0.0.1:7633`. Vicent never dials Brine. 404 or 410 to the
  upgrade: Brine does not try again.
- Text, Brine → Vicent: `{"ports":[5432,8000]}`, sorted, no repeats, at the start and when it
  changes (checked every 5 s). Vicent listens on these ports on its loopback, and stops
  listening on ports that leave the list. Brine ignores text from Vicent.
- Binary, both ways: `kind` (1 byte), `stream` (4 bytes, big-endian, unsigned), `payload`.
  Vicent chooses stream ids, one per connection, not reused while that stream is open.
  - `1` open, Vicent → Brine, payload the port (2 bytes, big-endian). No acknowledgement:
    Vicent may send data at once; Brine queues it while it dials.
  - `2` data, both ways, payload 1 to 32768 bytes. A bigger message breaks the tunnel; a
    message is up to 32773 bytes, so a read limit must allow that.
  - `3` close, either side, empty payload: the stream is over; the other side closes its
    connection. A close for an unknown stream is ignored.
  - `4` window, both ways, payload 4 bytes (big-endian, unsigned): how many more bytes of
    data the sender of this frame takes on that stream.
- Windows: on a new stream each side may send 262144 bytes (256 KiB) of data; then only
  what the other side grants with `4`. Each side grants as it hands the bytes to the
  connection at its end (Brine: once half the window was written). Data beyond the window
  closes the stream. Neither side's WebSocket reader ever waits on one stream: a slow
  reader slows its own sender only.
- Refusals are a close for that stream, at once: a port not in Brine's current list, an id
  already open, a 65th open stream, an open payload that is not 2 bytes, a dial that fails
  (10 s). Data for an unknown stream is ignored.
- Limits: 64 open streams per tunnel; a stream with no data either way for 5 minutes is
  closed by Brine; a write to the WebSocket that blocks for 30 s breaks the tunnel.
- Brine dials only listed ports, only in that project's session's container
  (`brine-launch dial`): never another session, this computer or another address. The dev
  server's own port, 7633 and 7634 are never listed. Brine never wakes Vicent for a tunnel.
- The end: Brine closes with status 1000 when the session stops or the link moves on. Vicent
  closes with status 1000 when the project closes; Brine then does not come back. Any other
  cut: Brine connects again after 1 s, 2 s… up to 15 s (back to 1 s after a tunnel that
  worked), sends the ports, then the settings (`POST …/env`) if the person said yes.
- A tunnel that is down is tried again at once when the link's page is asked for (the person
  opens the project in the tab), e.g. after the project was deleted in Vicent and restored.

#### Stills

- Part `stills` of `POST /api/brine/projects`, after `meta` and `bundle`, with content type
  `application/zip`, present only when at least one picture was taken. Entries are stored
  (not compressed).
- `<n>.png` (1280×800) and `<n>-phone.png` (390×844): `n` is the index of the path in
  `meta.paths` (`0.png` is the first, the current screen). At most 5 paths (indexes 0 to 4);
  a picture that failed is missing, so names can skip. Each is a PNG of the page, at most
  8 MiB; all together at most 20 MiB. Vicent picks the size closest to the frame.
- `paths.json`: an object from each entry's name to its path, e.g.
  `{"0.png":"/login","0-phone.png":"/login","2.png":"/settings"}`. Only the entries in the zip
  are in it.
- Open waits for the pictures up to 3 s; later ones go afterwards, one at a time:
  `PUT /api/brine/projects/{id}/frames/{fid}/still`, `image/png`, answered 204, at the
  frame's own `width`×`height` from `GET /api/brine/projects/{id}` (narrower than 600 as a
  phone; 1280×800 when absent or outside 200 to 3840).
  After each open, every frame of the project gets a fresh one once, over an old still too
  (the paths in the zip excepted). Between opens, Brine sends one for each frame whose `still`
  is false in `GET /api/brine/projects/{id}`, when the session's server answers, checked every
  30 s while the tunnel is up; each path is tried once until the next open. 404 or 405: an
  older Vicent, not tried again for that link.
- A broken page gets no picture, in the zip or after: one that does not load, answers 5xx,
  or shows a dev server's error overlay (`vite-error-overlay`, an open Next.js error dialog
  in `nextjs-portal`, `#webpack-dev-server-client-overlay`; Nuxt's and Astro's error pages
  answer 5xx). After an open, such a frame's old still is removed with
  `DELETE /api/brine/projects/{id}/frames/{fid}/still` (204, also when it has none; 404 or
  405 from an older Vicent is ignored). A page that failed otherwise (no server, a timeout)
  keeps its still.
- Pictures are taken with the person's own cookies for that preview (the ones the app's server
  already receives through Brine's preview proxy), kept in memory for 24 h and handed to the
  browser in the session's container on its standard input: never in a log, a command line,
  the environment or anything sent to Vicent. Only the PNG leaves.

### References

A repository Vicent may read while it designs one project (a design system, the app's
other site).

- Vicent's page posts `{vicentPickRepo: {project}}` to Brine's page (checked: the frame's
  own window and origin, an id of `[A-Za-z0-9_-]{1,64}`). Brine shows the picker: its
  projects, and the repositories of the connected GitHub account that are not one yet.
  Vicent never sees the list. Not for view-only devices.
- On a choice: `PUT /api/brine/projects/{id}/references/{ref}`, multipart, `meta` (JSON
  `{name, commit}`; `commit` is a label, the repository's commit at HEAD: the bundle's own
  commit differs, since it has no parents and fewer files) then `bundle`: one commit without
  parents, branch `refs/heads/main` (and `HEAD` pointing at it), holding the tracked files at HEAD less submodules,
  `.env*`, keys and token files (`*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.jks`, `*.keystore`,
  `*.ppk`, `*.asc`, `*.gpg`, `*.kdbx`, `id_rsa`/`id_ecdsa`/`id_ed25519`/`id_dsa` but their
  `.pub`, `.netrc`, `.npmrc`, `.pypirc`, `.git-credentials`, `.htpasswd`, `credentials`,
  `credentials.json`), even when tracked; uncommitted work never goes. At most 100 MiB,
  10 references a project. `{ref}` is `p-<project id>` or `gh-<owner-name>`, lowercase
  `[a-z0-9-]`. The same `{ref}` again replaces it (**Refresh**: the repository's current
  HEAD). `DELETE` the same path removes it (404 is taken as gone).
- Built from Brine's folder of the project at HEAD, or from a clone of the GitHub repository
  made once with its account (not made a project), fetched again with that account at each
  add or **Refresh**, at its default branch as GitHub has it; the folder is only read (the work is in a
  throwaway repository that borrows its objects).
- Audit: `vicent_reference` (`kind:id`), `vicent_reference_removed`.

The bodies as Brine's code sends them (`clis`, Open's `meta`, a reference's `meta`) are in
`internal/vicent/testdata/bridge-*.json`, written by `TestBodyFixtures`
(`BRINE_UPDATE_FIXTURES=1` rewrites them); commits read `<commit>`, the link id `<link>`.

### By conversation

`vicent_open`, `vicent_add_screen`, `vicent_ask`, `vicent_status`, `vicent_look` (answers with
the PNG), `vicent_cancel`, `vicent_add_reference` (a Brine project's name or `owner/name` on GitHub, for
the project the session has open) follow the autonomy rules and are audited. `vicent_propose` only
prepares the review and notifies full-access devices: nothing is applied, in every mode. When
the app has `.env` settings the person has not answered about, `vicent_open` opens the screen
without them, and its answer says so and how to allow them (Open in Vicent once from the
preview).

Audit actions: `open_in_vicent`, `review_from_vicent`, `accept_from_vicent`,
`undo_from_vicent`, `vicent_to_agent`, `vicent_settings` (yes/no), `vicent_start_server`, and
the tools' own.
