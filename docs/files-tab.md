# Project files

Built 2026-12-22. Each project has a **Files** screen (`/p/<project>/files`), opened from
the sidebar (the file icon next to a project, or its menu) and from the project's page. It
edits the project's **main**, not a session: a tree on the left, an editor on the right,
for the small changes that are quicker by hand than by asking. Edits form a draft that is
reviewed and sent to main as one commit in your name.

## Pieces

| Piece                              | What it does                                                                                       |
| ---------------------------------- | -------------------------------------------------------------------------------------------------- |
| `internal/projfiles/projfiles.go`  | The working copy, the draft, bring-in and conflicts, the review diff, sending; the `.env` set.     |
| `internal/projfiles/orch.go`       | Sends through `orch.Publisher`: a container, the gitleaks scan, a pull request.                    |
| `internal/session/workfiles.go`    | Path checks; writes a project's `.env` files into a session's container.                           |
| `internal/api/projfiles.go`        | `/api/v1/projects/{id}/files/…`, `/api/v1/projects/{id}/env/…`, `/sessions/{id}/main-news`.        |
| `ui/src/components/files.tsx`      | The screen: tree, draft bar, editor side, review, `.env` sheets; a list then the editor on phones. |
| `ui/src/components/code-editor.ts` | CodeMirror 6, its theme and the `.env` masking. Loaded when a file first opens.                    |
| `ui/src/lib/workfiles.ts`          | API calls, languages by name, `.env` values, the open file against the disk (`openReducer`).       |

## The working copy

`<data>/projects/<id>/files` is a clone of the project's folder (the mirror sessions clone
from is only fetched, never changed) on a branch `brine-files`. Opening the screen fetches
the remote and moves `refs/brine/main` to its default branch. Git hooks are off in it, and
no container ever writes there; still, every path is opened through `os.Root` and a link
into `.git` is refused. git's own template (`init.templateDir`) is not used, and the
folders git needs (`info/`) are made by Brine; a copy a failure left half made is finished
the next time the screen opens.

A project whose folder has no origin has no main to edit: the screen says so and shows the
commands to add one. It does not commit into the folder itself, which is the person's own
checkout.

## The draft

The draft is the working copy's uncommitted changes, so it survives closing the page and a
restart. The bar says **N changes not sent**, with **Discard** per file or all.

- **main moved.** If main has commits the draft does not, the screen says so and
  **Bring them in** stashes the draft, moves to the new main and puts the draft back. Where
  both changed the same lines, the file is marked as a conflict with git's markers; edit it
  (saving without markers resolves it) or pick **Take mine** / **Take main's**. Sending is
  refused while the draft is behind main or has conflicts.
- **Ask for main** opens the review: the diff per file, as in Send to Brine's review, and a
  commit message. **Send to main** commits in your name (the folder's git identity, or your
  GitHub login with its `noreply` address) and pushes through the same path as
  `publish_branch`: in a container, after a gitleaks scan, never forced. A failed push
  undoes the commit and keeps the draft.
- **Protected main.** If the remote refuses the push (a protected branch, a pre-receive
  hook), the review offers **Send as a branch and open a pull request**: the draft goes to
  `brine/files-<time>`, a pull request is opened, and the working copy returns to main.
- **Approval.** Pressing Send in the review is the person's own approval, as Publish is in
  the UI; it is not an agent's action, so it does not wait in Approvals. It is audited.

## Sessions hear about it

After a send, the project's open sessions show **main has new commits** with **Bring into
session** (the same import as a session's update from the remote: main comes in as
`github/<branch>`, the session's own work is kept) or **Not now**. Nothing in a session
changes by itself.

## `.env` files, outside git

`.env` and `.env.*` never enter the working copy or a commit. On this screen they are listed
under **Outside git** and kept by Brine for the project, encrypted in the vault like every
other secret (`project-env/<project id>`). Each new session of the project gets a copy, and
**Apply to open sessions** writes them into running ones. They are written in the session's
container (`putEnvScript`): the path is checked in the daemon and again with `realpath`
there, so a link cannot lead out of `/workspace` or into `.git`; new files are mode 600;
`.env` and `.env.*` are added to the clone's `info/exclude`.

Values are hidden until their eye is pressed (or the cursor is on their line).

## Rules

- **Saves name the version they replace** (the SHA-256 of what was read). If the file
  changed, the save is refused (409) and the editor shows **Reload from disk** or
  **Overwrite**.
- **Files over 1 MB and binary files** do not open: the screen shows their size.
- **View-only devices** browse and read main, but change nothing (the daemon refuses every
  non-GET for them) and never see the `.env` set, not even its names.
- **Audited**: `edit_project_file`, `delete_project_file`, `make_project_folder`,
  `rename_project_file`, `discard_project_draft`, `bring_main_into_draft`,
  `resolve_project_conflict`, `send_project_files` (with the commit or branch),
  `edit_project_env`, `delete_project_env`, `apply_project_env` and
  `bring_main_into_session`.

## Editor

CodeMirror 6: modular (only what is imported ships), works with touch keyboards (Monaco
does not support phones), small next to Monaco, and actively maintained. The core is one
chunk (~125 KB gzipped) fetched the first time a file opens; each language (JavaScript and
TypeScript, JSON, CSS, HTML, Markdown, Python, YAML, Go, Rust, SQL, shell, TOML,
Dockerfile, `.env`) is a chunk of its own, fetched when a file needs it. Colours come from
the theme's `--syn-*` and `--editor-*` variables, so it follows every theme.
