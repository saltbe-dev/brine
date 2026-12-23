# The Gunter tab

Built 2026-12-22. Gunter is Saltbe's MCP firewall and security audit tool. Brine installs it
on request, runs it in a container of its own, sends the guarded MCP servers of the sessions
through it, and shows it at `/gunter`. Gunter's own code is not part of this repository; this
page is the bridge Brine keeps (contract `bridge/1`) and where it departs from the contract.

## Pieces

| Piece                                           | What it does                                                                                                           |
| ----------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| `internal/gunter/install.go`                    | Install and update of a pinned release, SHA-256 checked twice (`SHA256SUMS` and the pin).                              |
| `internal/gunter/gunter.go`, `container.go`     | Settings, guarded servers, `bridge.json`, the container, health, states and `gunter.status` events, `Route`.           |
| `internal/gunter/client.go`, `dial.go`          | The admin API client; Brine reaches Gunter through `brine-launch dial`, inside Gunter's container.                     |
| `internal/gunter/approvals.go`                  | Held calls (`/v1/approvals`) asked in Brine's approvals (`orch.Gate.Ask`); no answer = Gunter denies at expiry.        |
| `internal/gunter/fixes.go`                      | The requests loop: `fix_session`, `fix_ready`, `fix_help`, `memory`; re-test, merge, pull request, reject.             |
| `internal/gunter/proxy.go`                      | `/gunter/mcp/NAME` on Brine's MCP endpoint: a session's token in, Gunter's HTTP token out.                             |
| `cmd/brine-launch/gunter.go`, `app.go`          | The guarded servers in each CLI's MCP config; `brine-launch app start --name gunter` with the secrets on stdin.        |
| `internal/session/gunter.go`                    | Which servers a session gets when it starts (`Route`), fix sessions (`created_by: gunter`).                            |
| `cmd/brine/gunter.go`                           | The daemon's side: the gate, fix sessions as Brine sessions, lessons in Chip or Brine's memory.                        |
| `internal/api/gunter.go`                        | `/api/v1/gunter…`, and the admin routes the tab may call (an allow list; approvals and requests are never among them). |
| `ui/src/components/gunter.tsx`, `lib/gunter.ts` | Menu item and tab; the held calls in `ApprovalDock`.                                                                   |

## The rule

- **Gunter off** (for Brine, or for a project): sessions are exactly as before. They get no
  guarded server.
- **On and reachable**: a session of the project gets the guarded servers, all through Gunter.
- **On and down**: the session starts without them, the user is told (`gunter.denied`, a
  push), and `/gunter/mcp/…` answers 503. Nothing reaches a guarded server around Gunter.

Brine's own `brine` and `browser` servers never change. The guarded servers are a new list in
the tab (an HTTP address with an optional token, or a command run in Gunter's container); a
token goes to Brine's vault and reaches only Gunter, on `brine-launch`'s stdin.

## Install

Nothing is downloaded before someone clicks **Install**. Brine installs only a version in
`gunter.Pins` (version → `gunter_linux_<arch>` → SHA-256): the tag's `SHA256SUMS` must match
the download and the pin must match both. The file must be a 64-bit Linux executable for the
CPU (256 MiB at most); it is renamed into `<data>/apps/gunter/`. Gunter's repository is private
for now, so the download uses Brine's GitHub sign-in, from an account that can read it.
`BRINE_GUNTER_BIN` runs a binary of one's own instead (not installed nor updated by Brine).

## The container

- `brine-a-<hash>`, label `dev.saltbe.brine.app=gunter`, Brine's session image and hardening.
  No container runtime inside, no socket.
- `<data>/apps/gunter/home` is `/home/brine` (`GUNTER_HOME=/home/brine/.gunter`); the binary is
  mounted read-only at `/opt/gunter/bin/gunter`. Each project with Gunter on is mounted at its
  own path, read-write (fixes are branches and worktrees there).
- Gunter listens on `127.0.0.1:8930` inside; Brine dials it with `brine-launch dial`. Both
  tokens (admin, HTTP) and the upstream tokens go on stdin, never in the spec or a file.
- Recreated when `bridge.json`, the roots or a secret change. Health every 15 s; a healthy
  answer is cached for 2 s.

## Fixes

In **Fix** mode Gunter asks for a session per serious finding. Brine opens a session of the
project's fix CLI (tab setting) at Gunter's branch, sends Gunter's prompt, and when a turn ends
with a commit, brings it into Gunter's worktree (`merge --ff-only`) and calls `fix/{id}/done`.
A ready fix shows its title, text, diffstat and diff; **Merge** and **Open a pull request** ask
for confirmation first and the API refuses them without `confirm: true`. Merge needs the base
branch checked out, clean and unchanged. Lessons (`memory`) go to Chip while it is on, else to
Brine's memory as a fix note; with memory off they stay in Gunter.

## Differences from the contract

- No private network named `gunter`: Gunter listens on loopback in its container and Brine
  dials in. Sessions reach it only through Brine's `/gunter/mcp/NAME`, with their own
  `brine_gun_` token; Gunter's HTTP token stays in Brine.
- `GUNTER_HOME` is a private folder, not a named volume; projects keep their host paths
  instead of `/workspace/PROJECT`.
- Brine's own client, as the Go `bridge` package was not reachable.
- Server names have no `.` (Codex reads them in dotted keys).
- Gunter's `/v1/texts` are not used: the tab has its own texts in en, pt-BR, es and fr.
