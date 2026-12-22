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

## Settings

| Variable         | Default                     |                                                                               |
| ---------------- | --------------------------- | ----------------------------------------------------------------------------- |
| `BRINE_CHIP_URL` | `https://chip.saltbe.cloud` | Chip's server; https, or http on a loopback address; `off` removes the option |

Connections use TLS 1.2 or later with the normal checks, follow no redirects and time out after
30 seconds.
