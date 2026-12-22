# The Files tab

Built 2026-12-22. A session's screen has a **Files** tab next to its terminals and Preview:
the session's clone as a tree on the left, an editor on the right. It is for the small
edits that are quicker by hand than by asking (a `.env`, a config file). What it saves
enters the session like any edit, without a commit.

## Pieces

| Piece                              | What it does                                                                                 |
| ---------------------------------- | -------------------------------------------------------------------------------------------- |
| `internal/session/workfiles.go`    | List, read, save, make a folder, rename, delete; all in the session's container.             |
| `internal/api/files.go`            | `/api/v1/sessions/{id}/work/…`: `tree`, `file` (GET, PUT, DELETE), `dir`, `move`.            |
| `ui/src/components/files.tsx`      | The tab: tree, editor side, dialogs; a list then the editor on phones.                       |
| `ui/src/components/code-editor.ts` | CodeMirror 6, its theme and the `.env` masking. Loaded when a file first opens.              |
| `ui/src/lib/workfiles.ts`          | API calls, languages by name, `.env` values, the open file against the disk (`openReducer`). |

## Rules

- **Nothing runs on the host.** Every operation is one `sh` script run in the session's
  container, as the diff is: host tools never touch a clone a container writes to, and what
  the container answers is treated as untrusted (bounded, parsed, never executed).
- **Paths stay inside the clone.** The daemon accepts only relative paths without `..`,
  control characters or a `.git` part. In the container, `realpath` of the file (or, to
  create, rename or delete, of its folder) must land inside `/workspace` and outside
  `/workspace/.git`, so a symbolic link cannot lead out. Deleting a link deletes the link.
- **Saves name the version they replace** (the SHA-256 of what was read). If the file
  changed, the save is refused (409) and the editor shows **Reload from disk** or
  **Overwrite**. While a file is open, the tab compares it with the disk every 10 seconds
  and when the window gets the focus: without unsaved edits it follows the disk, with them
  it shows the same choice.
- **Files over 1 MB and binary files** (a NUL byte, or not UTF-8) do not open: the tab shows
  their size.
- **`.env` and `.env.*`**: values are hidden until their eye is pressed (or the cursor is on
  their line, to edit them). If git does not ignore the file (`git check-ignore`, in the
  container), the editor says so, and saving first asks: **Add it to .gitignore and save**,
  **Save anyway** or cancel.
- **View-only devices** browse and read, but change nothing (the daemon refuses every
  non-GET for them) and never open a `.env`.
- **Audited**: saving (`edit_file`), deleting (`delete_file`), making a folder
  (`make_folder`) and renaming (`rename_file`), with the path. These are a person's own
  edits, so they do not go through the agent's approvals.

## Editor

CodeMirror 6: modular (only what is imported ships), works with touch keyboards (Monaco
does not support phones), small next to Monaco, and actively maintained. The core is one
chunk (~125 KB gzipped) fetched the first time a file opens; each language (JavaScript and
TypeScript, JSON, CSS, HTML, Markdown, Python, YAML, Go, Rust, SQL, shell, TOML,
Dockerfile, `.env`) is a chunk of its own, fetched when a file needs it. Colours come from
the theme's `--syn-*` and `--editor-*` variables, so it follows every theme.
