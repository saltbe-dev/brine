# Chip in Brine

Chip is Saltbe's memory for agents, a paid product on its own server. Brine's own memory
([memory-design.md](memory-design.md)) stays free and on your computer. With Chip on, new
sessions use Chip instead. This page is Brine's side; Chip's server checks everything again.

## Turning it on

Settings → Saltbe account → **Use Chip** (off by default).

1. Brine stores the switch (`chip.enabled`).
2. If the Saltbe sign-in was not granted the `chip` scope, Brine asks the page to sign in
   again. That sign-in, and only that one, asks for `chip` as well.
3. Saltbe then puts `saltbe_products` in the token and in `userinfo`. Brine keeps the
   granted extra scopes and the products it knows (`chip`, `chip_cloud`) in the profile and
   reads them again every 5 minutes while the status is shown.
4. Chip is **active** when it is turned on, the sign-in has the `chip` scope and the account
   has `chip` or `chip_cloud`. Otherwise the card says what is missing (with a link to the
   Saltbe account page when the account has no Chip) and Brine keeps its own memory.

**Stop using Chip** turns it off. The projects' keys stay in the vault, so turning it on again
reuses them; they can be revoked on Chip's Connect page.

## What Brine does while Chip is active

| What                                     | How                                                                                                             |
| ---------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| A session's memory tools                 | Same names, on Brine's MCP server. Brine calls Chip's `/mcp` with the project's Chip key, as the session's CLI. |
| A session's brief, as its CLI starts     | The same brief, in the CLI's own instructions (see "Sessions" below).                                           |
| Brine's own agent (sees every project)   | Chip's `/api/v1/memory…` with the Saltbe access token. Forgetting a project or everything is done in Chip.      |
| A task's note, when the task is reviewed | `POST /api/v1/memory`, author `task` (Chip's review applies). The changed files go in the text.                 |
| The brief for a task's session           | `GET /api/v1/memory/brief?project=…&tools=true`; nothing when Chip's brief is off for the project.              |
| The status card                          | `GET /api/v1/memory/status`, every 30 seconds at most while the card is open.                                   |

- **Keys.** One `chip_k_…` key per project, made with `POST /api/v1/keys` (label `Brine`)
  after registering the project (`POST /api/v1/projects`, `ensure`). Kept in Brine's vault as
  `chip.key.<project id>` and removed from memory notes like every vault value. It never
  enters a session, a log, a process argument or a file. When Chip refuses a key (revoked, or
  its project removed there), Brine makes a new one, once.
- **No fallback.** When Chip cannot reach the notes (`503 vault_offline`: the account keeps
  them on the person's computer and `chip-vault` is not running) or cannot be reached, the
  tool says so and the session goes without memory. Nothing is written to Brine's memory
  instead, and a reviewed task's note is not kept.
- **Brine's notes.** They stay in `memory.db`, untouched, and are not used for new sessions.
  Turning Chip off brings them back.
- **Nothing of Chip in Brine.** Brine sends plain HTTP; the token's signature, the scope, the
  product, the key and its project are checked on Chip's server on every call.

## Sessions

Every coding session (Claude Code, Codex, Gemini CLI, Antigravity, and Claude Code with a
local model) gets memory while it is on, Chip's or Brine's own:

- **The memory tools.** The session's container is given Brine's MCP endpoint (the host
  gateway, or the socket on rootless Podman) and its CLI a token of its own,
  `brine_mem_<session>_…`, on `brine-launch`'s stdin. With that token the CLI sees only the
  memory tools, for its own project; Brine's other tools are refused, even by name. Where
  the endpoint is on the host's loopback (rootless Podman with slirp4netns), a session is
  never given the loopback: it goes without memory tools.
- **The brief.** As the CLI starts, Brine asks for the project's brief (Chip's, or Brine's own
  when its brief is on) and puts it in the CLI's instructions: Claude Code's system prompt
  (`--append-system-prompt`), Codex's `developer_instructions`, a context file of its own for
  Gemini CLI (`~/.gemini/BRINE-MEMORY.md`, next to the person's `GEMINI.md`), the MCP
  server's instructions for Antigravity. The agent starts knowing what earlier sessions
  found, and searches instead of reading the code again. A task's session has it there
  already, so the task's prompt does not repeat it.
- **First use.** A project nothing has used with Chip yet is registered on the first call
  (its key is made then).
- `brine-launch` speaks protocol 3 for this. A session whose image's launcher is older starts
  without memory, as before.

## The Chip tab

**Chip**, in the menu right under Vicent, shows Chip's own screens inside Brine, in a frame:
nothing opens in another window, and Brine carries none of Chip's screens.

1. The page asks Brine's daemon, `POST /api/v1/chip/embed`. The daemon asks Chip,
   `POST /api/v1/embed/ticket`, with its Saltbe access token, which never reaches the page.
   Chip answers with its `/embed` page and a ticket that works once, for a minute, in the
   address's fragment. The daemon takes only Chip's own origin and `/embed`.
2. The frame (`sandbox="allow-scripts allow-same-origin allow-forms allow-downloads"`: no
   popups, no top navigation) trades the ticket for a token of its own. Brine's CSP allows
   Chip's origin in `frame-src`.
3. When the frame needs a new ticket it posts `{type: "chip:need-ticket"}`; Brine answers
   `{type: "chip:ticket", ticket}`, posted to Chip's origin only. Brine takes the frame's
   messages only from its window and Chip's origin.
4. While Chip is not used, the tab is Brine's showcase of Chip, with a button to use it (or
   to sign in, or to get it on the Saltbe account page). View-only devices get no frame.

The frame stays loaded across tabs, like Vicent's. While Brine, which keeps the notes, is
connecting to Chip, a line above the frame says so.

## Brine as the vault

With **Chip** (not Chip Cloud) the account's notes stay on the person's computer, sealed by
Chip's server. Brine keeps them, so nobody installs `chip-vault`:

- While Chip is active and the account has `chip` without `chip_cloud`, Brine's daemon polls
  Chip's server (`POST /vault/poll`, a long poll) with its Saltbe access token, renewed as it
  expires. Chip's server checks the token, the `chip` scope and the product on every poll.
- Brine stores what Chip hands it in `<data dir>/chip-vault/` (folder 0700, files 0600): a
  manifest and chunks, sealed with a key only Chip's server holds. Brine never has a key and
  never opens them; it stores them, gives them back and forgets them when told. Chunk files
  are named from two numbers only, so no request can name a path.
- `internal/chipvault` is only that vault side: the store, the long poll and the wire types.
  Nothing of how Chip works is in Brine. A test fails if Brine imports any of Chip's code, or
  if the vault imports SQL, SQLite or AES.
- The card says "Notes kept on this computer, sealed", whether Brine is connected, the last
  sync and the size on disk: never what the notes say.
- One computer keeps an account's notes at a time. Another one (another Brine, or a
  `chip-vault`) takes over: this Brine stops and the card says so. Stop using Chip and use it
  again to take them back. With Brine as the vault, `chip-vault` is not needed.
- Each poll says which protocol version the vault speaks (`proto`, 1 today; missing means
  1). A Chip server older than that answers 409 `proto`: the vault stops, the card says Chip
  will work after its update, and Brine tries again an hour later.
- Turning Chip off or signing out stops the vault; the sealed files stay on disk.

## When the account loses Chip

An account that loses Chip (stops paying) may export its notes for 30 days, and nothing else.
Chip's server counts the days and says so (`GET /api/me`: `plan_state` `export`,
`export_until`); Brine asks it at most every 5 minutes while Chip is turned on and the account
has no Chip product:

- Sessions and the memory tools do not use Chip (Chip is not active): new sessions use Brine's
  own memory if it is on.
- The Chip tab still opens Chip's screens, read only, with the notes and the way to export
  them. A line over them says until when, with a link to subscribe again. Chip's page asks for
  the account page with `{type: "chip:open-account"}`; Brine opens Saltbe's account page in a
  new tab (Chip's page never moves Brine's).
- The Chip card in Settings says until when, and opens the tab.
- With Chip (not Chip Cloud), Brine keeps the vault connected so the notes can be read. Chip's
  answers then say `mode: "export"`: Chip only reads, and the vault refuses any write.
- After the 30 days Chip answers 403 `no_product`: the vault stops for good (it is not
  retried) and the tab shows the showcase. The sealed files stay on disk; if the account gets
  Chip again, Brine connects them again by itself.

| Variable         | Default                     |                                                                               |
| ---------------- | --------------------------- | ----------------------------------------------------------------------------- |
| `BRINE_CHIP_URL` | `https://chip.saltbe.cloud` | Chip's server; https, or http on a loopback address; `off` removes the option |

Connections use TLS 1.2 or later with the normal checks, follow no redirects and time out after
30 seconds.
