import { cn } from "../brand";
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode, type RefObject } from "react";
import type { EditorView } from "@codemirror/view";
import type * as CodeEditorModule from "./code-editor";
import { ApiError } from "../lib/api";
import { useReadOnly } from "../lib/me";
import { setLeaveGuard } from "../lib/router";
import type { Session } from "../lib/sessions";
import {
  baseName,
  formatSize,
  isConflict,
  isDirty,
  isEnvFile,
  isHeavy,
  joinPath,
  languageOf,
  MAX_EDIT,
  nameProblem,
  opened,
  openReducer,
  parentOf,
  sortEntries,
  workApi,
  type Open,
  type OpenAction,
  type WorkEntry,
} from "../lib/workfiles";
import { ConfirmSheet } from "./dialogs";
import { Icon } from "./icons";
import { MenuButton, type MenuItem } from "./menu";
import { Field, Sheet } from "./sheet";

/** How often an open file is compared with the disk while the tab shows. */
const DISK_MS = 10_000;
/** How long "Saved" stays. */
const SAVED_MS = 2_000;

const touch = typeof matchMedia !== "undefined" && matchMedia("(pointer: coarse)").matches;
const saveKey =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)
    ? "⌘S"
    : "Ctrl+S";

interface Dir {
  entries?: WorkEntry[];
  truncated?: boolean;
  loading?: boolean;
  error?: string;
}

/** What the right side shows. */
type Shown =
  | { kind: "none" }
  | { kind: "loading"; path: string }
  | { kind: "text"; open: Open }
  | { kind: "blocked"; path: string; size: number; why: "binary" | "large" }
  | { kind: "error"; path: string; message: string };

type Dialog =
  | { kind: "new"; folder: boolean; dir: string }
  | { kind: "rename"; path: string; dir: boolean }
  | { kind: "delete"; path: string; dir: boolean }
  | { kind: "leave"; then: () => void }
  | { kind: "env"; path: string };

const shownPath = (s: Shown) => (s.kind === "none" ? "" : s.kind === "text" ? s.open.path : s.path);
const inside = (p: string, dir: string) => p === dir || p.startsWith(dir + "/");

/** The Files tab: the session's clone as a tree, and an editor. */
export function FilesPane({
  session,
  active,
  onError,
  onDirty,
}: {
  session: Session;
  /** The tab shows (the pane stays mounted behind the others, edits and all). */
  active: boolean;
  onError: (m: string) => void;
  onDirty: (dirty: boolean) => void;
}) {
  const sid = session.id;
  const readOnly = useReadOnly();
  const [dirs, setDirs] = useState<Record<string, Dir>>({});
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set([""]));
  const [shown, setShown] = useState<Shown>({ kind: "none" });
  /** The folder new files go in: the one last opened, or the open file's. */
  const [here, setHere] = useState("");
  /** Phones show either the list or the editor. */
  const [phoneEditor, setPhoneEditor] = useState(false);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [saving, setSaving] = useState(false);
  const [savedAt, setSavedAt] = useState(0);
  /** A committable .env the person already chose to save as it is. */
  const envOk = useRef(new Set<string>());
  const view = useRef<EditorView | null>(null);

  const open = shown.kind === "text" ? shown.open : null;
  const dirty = !!open && isDirty(open);
  const path = shownPath(shown);

  const act = useCallback((a: OpenAction) => {
    setShown((s) => (s.kind === "text" ? { kind: "text", open: openReducer(s.open, a) } : s));
  }, []);

  // ---- the tree
  const load = useCallback(
    (dir: string) => {
      setDirs((d) => ({ ...d, [dir]: { ...d[dir], loading: true, error: undefined } }));
      workApi
        .tree(sid, dir)
        .then((r) => setDirs((d) => ({ ...d, [dir]: { entries: sortEntries(r.entries), truncated: r.truncated } })))
        .catch((e: Error) => setDirs((d) => ({ ...d, [dir]: { ...d[dir], loading: false, error: e.message } })));
    },
    [sid],
  );
  useEffect(() => load(""), [load]);

  const toggle = (dir: string) => {
    setHere(dir);
    setExpanded((s) => {
      const n = new Set(s);
      if (n.has(dir)) n.delete(dir);
      else {
        n.add(dir);
        if (!dirs[dir]?.entries) load(dir);
      }
      return n;
    });
  };
  /** Opens every folder above p, so it shows in the tree. */
  const reveal = (p: string) => {
    const above: string[] = [];
    for (let d = parentOf(p); d; d = parentOf(d)) above.push(d);
    setExpanded((s) => new Set([...s, ...above]));
    for (const d of above) if (!dirs[d]?.entries) load(d);
  };
  const refresh = () => {
    for (const d of Object.keys(dirs)) if (d === "" || expanded.has(d)) load(d);
  };

  // ---- the file
  /** Runs then now, or after asking what to do with unsaved edits. */
  const leaving = (then: () => void) => (dirty ? setDialog({ kind: "leave", then }) : then());

  const openFile = (p: string) => {
    if (p === path && shown.kind !== "error") {
      setPhoneEditor(true);
      return;
    }
    leaving(() => {
      setShown({ kind: "loading", path: p });
      setHere(parentOf(p));
      setPhoneEditor(true);
      workApi
        .read(sid, p)
        .then((f) => {
          if (f.too_large || f.size > MAX_EDIT) setShown({ kind: "blocked", path: p, size: f.size, why: "large" });
          else if (f.binary) setShown({ kind: "blocked", path: p, size: f.size, why: "binary" });
          else setShown({ kind: "text", open: opened(f) });
        })
        .catch((e: Error) => setShown({ kind: "error", path: p, message: e.message }));
    });
  };

  const save = useCallback(
    (how: "normal" | "overwrite" | "env-ok" = "normal") => {
      if (!open || saving || readOnly) return;
      if (how === "env-ok") envOk.current.add(open.path);
      else if (isEnvFile(open.path) && open.committable && !envOk.current.has(open.path)) {
        setDialog({ kind: "env", path: open.path });
        return;
      }
      const text = open.text;
      const version = open.conflict === "gone" ? undefined : how === "overwrite" ? "any" : open.version;
      setSaving(true);
      workApi
        .save(sid, open.path, text, version)
        .then((r) => {
          act({ t: "saved", text, version: r.version, committable: r.committable });
          setSavedAt(Date.now());
          if (open.conflict === "gone") load(parentOf(open.path));
        })
        .catch((e: unknown) => {
          if (!isConflict(e)) return onError((e as Error).message);
          // Someone else saved first: show what is on disk now.
          return workApi
            .read(sid, open.path)
            .then((f) => act({ t: "disk", file: f }))
            .catch(() => act({ t: "disk", file: null }));
        })
        .finally(() => setSaving(false));
    },
    [open, saving, readOnly, sid, act, onError, load],
  );
  const saveRef = useRef(save);
  saveRef.current = save;

  // The open file against the disk: an agent may be editing it too.
  useEffect(() => {
    if (!active || !open || saving) return;
    const p = open.path;
    const check = () => {
      if (document.visibilityState !== "visible") return;
      workApi
        .read(sid, p)
        .then((f) => act({ t: "disk", file: f }))
        .catch((e: unknown) => {
          if (e instanceof ApiError && e.status === 404) act({ t: "disk", file: null });
        });
    };
    const id = setInterval(check, DISK_MS);
    window.addEventListener("focus", check);
    return () => {
      clearInterval(id);
      window.removeEventListener("focus", check);
    };
  }, [active, open?.path, saving, sid, act]);

  // Unsaved edits: the tab shows a dot, and leaving asks first.
  useEffect(() => {
    onDirty(dirty);
    if (!dirty) return;
    const before = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener("beforeunload", before);
    setLeaveGuard(() => confirm("Leave without saving your changes to the file?"));
    return () => {
      window.removeEventListener("beforeunload", before);
      setLeaveGuard(null);
    };
  }, [dirty, onDirty]);
  useEffect(() => () => onDirty(false), [onDirty]);

  useEffect(() => {
    if (!savedAt) return;
    const id = setTimeout(() => setSavedAt(0), SAVED_MS);
    return () => clearTimeout(id);
  }, [savedAt]);

  // ---- changes to the tree
  const create = async (name: string, folder: boolean, dir: string) => {
    const p = joinPath(dir, name.trim().replace(/\/+$/, ""));
    // "a/b/c.ts" makes a and b too.
    const parts = p.split("/");
    for (let i = 1; i < parts.length; i++)
      await workApi.mkdir(sid, parts.slice(0, i).join("/")).catch((e: unknown) => {
        if (!isConflict(e)) throw e;
      });
    if (folder) await workApi.mkdir(sid, p);
    else await workApi.save(sid, p, "");
    load(dir);
    const top = parts.slice(0, dir ? dir.split("/").length + 1 : 1).join("/");
    if (top !== p) load(top);
    reveal(p);
    if (folder) {
      setExpanded((s) => new Set([...s, p]));
      load(p);
      setHere(p);
    } else openFile(p);
  };

  const rename = async (from: string, name: string) => {
    const to = joinPath(parentOf(from), name.trim());
    if (to === from) return;
    await workApi.move(sid, from, to);
    load(parentOf(from));
    setShown((s) => {
      const sp = shownPath(s);
      if (!sp || !inside(sp, from)) return s;
      const np = to + sp.slice(from.length);
      return s.kind === "text" ? { kind: "text", open: { ...s.open, path: np } } : { ...s, path: np };
    });
    setExpanded((s) => new Set([...s].map((d) => (inside(d, from) ? to + d.slice(from.length) : d))));
    setDirs((d) => Object.fromEntries(Object.entries(d).filter(([k]) => !inside(k, from))));
  };

  const remove = (p: string) => {
    workApi
      .remove(sid, p)
      .then(() => {
        load(parentOf(p));
        if (path && inside(path, p)) {
          setShown({ kind: "none" });
          setPhoneEditor(false);
        }
        if (inside(here, p)) setHere(parentOf(p));
      })
      .catch((e: Error) => onError(e.message));
  };

  /** .gitignore gets the .env, then the .env is saved. */
  const ignoreAndSave = async (p: string) => {
    const gi = ".gitignore";
    let text = "";
    let version: string | undefined;
    try {
      const f = await workApi.read(sid, gi);
      text = f.content;
      version = f.version;
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) throw e;
    }
    const line = "/" + p;
    await workApi.save(sid, gi, (text && !text.endsWith("\n") ? text + "\n" : text) + line + "\n", version);
    if (!text) load("");
    saveRef.current("env-ok");
  };

  const rowMenu = (p: string, dir: boolean): MenuItem[] => [
    ...(dir
      ? [
          {
            label: "New file here",
            icon: "file" as const,
            onSelect: () => setDialog({ kind: "new", folder: false, dir: p }),
          },
          {
            label: "New folder here",
            icon: "folder" as const,
            onSelect: () => setDialog({ kind: "new", folder: true, dir: p }),
          },
        ]
      : []),
    { label: "Rename", onSelect: () => leaving(() => setDialog({ kind: "rename", path: p, dir })) },
    { label: "Delete", icon: "trash", danger: true, onSelect: () => setDialog({ kind: "delete", path: p, dir }) },
  ];

  const tree = (dir: string, depth: number): ReactNode => {
    const d = dirs[dir];
    if (!d?.entries) {
      if (d?.error)
        return (
          <div className="px-3 py-1.5 text-[12px] text-[var(--danger)]" style={{ paddingLeft: 12 + depth * 14 }}>
            {d.error}{" "}
            <button type="button" className="underline" onClick={() => load(dir)}>
              Retry
            </button>
          </div>
        );
      return (
        <div className="px-3 py-1.5 text-[12px] text-[var(--t4)]" style={{ paddingLeft: 12 + depth * 14 }}>
          Loading…
        </div>
      );
    }
    if (!d.entries.length && depth > 0)
      return (
        <div className="py-1 text-[12px] text-[var(--t4)] italic" style={{ paddingLeft: 30 + depth * 14 }}>
          empty
        </div>
      );
    return (
      <>
        {d.entries.map((e) => {
          const p = joinPath(dir, e.name);
          const isOpen = e.dir && expanded.has(p);
          const heavy = e.dir && isHeavy(e.name);
          const current = !e.dir && p === path;
          return (
            <div key={p} role="none">
              <div
                className={cn(
                  "group flex items-center pr-1 transition-colors",
                  current ? "bg-[rgb(var(--ink)/0.08)]" : "hover:bg-[rgb(var(--ink)/0.04)]",
                )}
              >
                <button
                  type="button"
                  role="treeitem"
                  aria-expanded={e.dir ? isOpen : undefined}
                  aria-selected={current}
                  className={cn(
                    "flex min-w-0 flex-1 items-center gap-1.5 text-left text-[12.5px]",
                    touch ? "py-2.5" : "py-[5px]",
                    current ? "text-[var(--t1)]" : "text-[var(--t2)]",
                    heavy && "opacity-45",
                  )}
                  style={{ paddingLeft: 8 + depth * 14 }}
                  title={heavy ? `${e.name}: made by tools, usually not edited by hand` : p}
                  onClick={() => (e.dir ? toggle(p) : openFile(p))}
                >
                  <span
                    className={cn(
                      "inline-flex w-3.5 shrink-0 text-[var(--t4)] transition-transform",
                      isOpen && "rotate-90",
                    )}
                  >
                    {e.dir ? <Icon name="chevron" size={12} /> : null}
                  </span>
                  <Icon name={e.dir ? "folder" : "file"} size={14} className="shrink-0 text-[var(--t4)]" />
                  <span className="truncate">{e.name}</span>
                  {e.link ? <span className="shrink-0 text-[10.5px] text-[var(--t4)]">↗</span> : null}
                  {current && dirty ? (
                    <i className="ml-1 size-1.5 shrink-0 rounded-full bg-[var(--wait)]" aria-label="unsaved" />
                  ) : null}
                </button>
                {readOnly ? null : (
                  <span
                    className={cn("shrink-0", !touch && "opacity-0 group-hover:opacity-100 focus-within:opacity-100")}
                  >
                    <MenuButton label={`Actions for ${e.name}`} items={rowMenu(p, !!e.dir)} size={24} />
                  </span>
                )}
              </div>
              {isOpen ? tree(p, depth + 1) : null}
            </div>
          );
        })}
        {d.truncated ? (
          <div className="py-1 text-[11.5px] text-[var(--t4)]" style={{ paddingLeft: 30 + depth * 14 }}>
            Only the first 2000 entries
          </div>
        ) : null}
      </>
    );
  };

  const list = (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-10 shrink-0 items-center gap-1 border-b border-[var(--line)] pr-1.5 pl-3">
        <span className="label flex-1 truncate">{session.name}</span>
        {readOnly ? null : (
          <>
            <button
              type="button"
              className="icon-btn"
              aria-label="New file"
              title={`New file in ${here || "the top folder"}`}
              onClick={() => setDialog({ kind: "new", folder: false, dir: here })}
            >
              <Icon name="file" size={15} />
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label="New folder"
              title={`New folder in ${here || "the top folder"}`}
              onClick={() => setDialog({ kind: "new", folder: true, dir: here })}
            >
              <Icon name="folder" size={15} />
            </button>
          </>
        )}
        <button type="button" className="icon-btn" aria-label="Refresh" title="Refresh" onClick={refresh}>
          <Icon name="refresh" size={15} />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain py-1" role="tree" aria-label="Files">
        {dirs[""]?.entries?.length === 0 ? (
          <p className="px-4 py-6 text-[12.5px] text-[var(--t4)]">This session has no files yet.</p>
        ) : (
          tree("", 0)
        )}
      </div>
    </div>
  );

  return (
    <div className="flex min-h-0 flex-1 bg-[var(--editor-bg)]" data-testid="files">
      <aside
        className={cn(
          "min-h-0 w-full flex-col border-[var(--line)] bg-[var(--panel)] md:flex md:w-64 md:shrink-0 md:border-r lg:w-72",
          phoneEditor && path ? "hidden" : "flex",
        )}
      >
        {list}
      </aside>
      <section className={cn("min-h-0 min-w-0 flex-1 flex-col md:flex", phoneEditor && path ? "flex" : "hidden")}>
        <EditorSide
          shown={shown}
          dirty={dirty}
          saving={saving}
          saved={!!savedAt}
          readOnly={readOnly}
          active={active}
          view={view}
          onBack={() => setPhoneEditor(false)}
          onEdit={(text) => act({ t: "edit", text })}
          onSave={() => saveRef.current()}
          onReload={() => act({ t: "reload" })}
          onOverwrite={() => save("overwrite")}
          onClose={() =>
            leaving(() => {
              setShown({ kind: "none" });
              setPhoneEditor(false);
            })
          }
        />
      </section>

      {dialog?.kind === "new" ? (
        <NameSheet
          title={dialog.folder ? "New folder" : "New file"}
          where={dialog.dir}
          action="Create"
          onSubmit={(n) => create(n, dialog.folder, dialog.dir)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "rename" ? (
        <NameSheet
          title={dialog.dir ? "Rename folder" : "Rename file"}
          where={parentOf(dialog.path)}
          initial={baseName(dialog.path)}
          action="Rename"
          onSubmit={(n) => rename(dialog.path, n)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "delete" ? (
        <ConfirmSheet
          title={`Delete ${baseName(dialog.path)}?`}
          body={
            dialog.dir
              ? `The folder ${dialog.path} and everything in it leave the session. Only what was committed can come back.`
              : `${dialog.path} leaves the session. Only what was committed can come back.`
          }
          action="Delete"
          danger
          onConfirm={() => remove(dialog.path)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "leave" && open ? (
        <Sheet title="Save your changes?" onClose={() => setDialog(null)}>
          <p className="mb-5 text-[13px] leading-relaxed text-[var(--t2)]">
            {baseName(open.path)} has changes that are not saved yet.
          </p>
          <div className="grid gap-2">
            <button
              type="button"
              className="btn primary lg"
              onClick={() => {
                const then = dialog.then;
                setDialog(null);
                const text = open.text;
                workApi
                  .save(sid, open.path, text, open.conflict === "gone" ? undefined : open.version)
                  .then((r) => {
                    act({ t: "saved", text, version: r.version, committable: r.committable });
                    then();
                  })
                  .catch((e: Error) =>
                    onError(isConflict(e) ? `${open.path} changed on disk: it was not saved.` : e.message),
                  );
              }}
            >
              Save
            </button>
            <button
              type="button"
              className="btn danger lg"
              onClick={() => {
                const then = dialog.then;
                setDialog(null);
                act({ t: "edit", text: open.saved });
                then();
              }}
            >
              Discard changes
            </button>
            <button type="button" className="btn ghost" onClick={() => setDialog(null)}>
              Cancel
            </button>
          </div>
        </Sheet>
      ) : dialog?.kind === "env" ? (
        <Sheet title="This .env would be committed" onClose={() => setDialog(null)}>
          <p className="mb-5 text-[13px] leading-relaxed text-[var(--t2)]">
            git does not ignore <span className="font-mono">{dialog.path}</span>, so its secrets would go into the
            session's next commit and to GitHub with it.
          </p>
          <div className="grid gap-2">
            <button
              type="button"
              className="btn primary lg"
              onClick={() => {
                const p = dialog.path;
                setDialog(null);
                ignoreAndSave(p).catch((e: Error) => onError(e.message));
              }}
            >
              Add it to .gitignore and save
            </button>
            <button
              type="button"
              className="btn lg"
              onClick={() => {
                setDialog(null);
                save("env-ok");
              }}
            >
              Save anyway
            </button>
            <button type="button" className="btn ghost" onClick={() => setDialog(null)}>
              Cancel
            </button>
          </div>
        </Sheet>
      ) : null}
    </div>
  );
}

function EditorSide({
  shown,
  dirty,
  saving,
  saved,
  readOnly,
  active,
  view,
  onBack,
  onEdit,
  onSave,
  onReload,
  onOverwrite,
  onClose,
}: {
  shown: Shown;
  dirty: boolean;
  saving: boolean;
  saved: boolean;
  readOnly: boolean;
  active: boolean;
  view: RefObject<EditorView | null>;
  onBack: () => void;
  onEdit: (text: string) => void;
  onSave: () => void;
  onReload: () => void;
  onOverwrite: () => void;
  onClose: () => void;
}) {
  if (shown.kind === "none")
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
        <Icon name="file" size={28} className="text-[var(--t4)]" />
        <p className="text-[13px] text-[var(--t2)]">Pick a file to open it</p>
        <p className="text-[12px] text-[var(--t4)]">
          {readOnly ? "This device can only view." : `Edits go into the session without a commit. ${saveKey} saves.`}
        </p>
      </div>
    );
  const path = shownPath(shown);
  const open = shown.kind === "text" ? shown.open : null;
  return (
    <>
      <div className="flex h-10 shrink-0 items-center gap-2 border-b border-[var(--line)] pr-1.5 pl-1.5 md:pl-3">
        <button type="button" className="icon-btn md:hidden" aria-label="Back to the files" onClick={onBack}>
          <Icon name="back" size={16} />
        </button>
        <span className="min-w-0 flex-1 truncate font-mono text-[12px]" title={path}>
          {parentOf(path) ? <span className="text-[var(--t4)]">{parentOf(path)}/</span> : null}
          <span className="text-[var(--t1)]">{baseName(path)}</span>
          {dirty ? (
            <i
              className="ml-2 inline-block size-1.5 rounded-full bg-[var(--wait)] align-middle"
              title="Not saved"
              aria-label="Not saved"
            />
          ) : null}
        </span>
        {open && !readOnly ? (
          <>
            <span className="text-[11px] text-[var(--t4)] max-sm:hidden" aria-live="polite">
              {saving ? "Saving…" : saved ? "Saved" : dirty ? "Not saved" : ""}
            </span>
            <button
              type="button"
              className={cn("btn sm", dirty && "primary")}
              disabled={!dirty || saving}
              title={`Save (${saveKey})`}
              onClick={onSave}
            >
              {saving ? "Saving…" : "Save"}
            </button>
          </>
        ) : readOnly && open ? (
          <span className="chip">View only</span>
        ) : null}
        <button
          type="button"
          className="icon-btn max-md:hidden"
          aria-label="Close the file"
          title="Close"
          onClick={onClose}
        >
          <Icon name="x" size={15} />
        </button>
      </div>
      {open?.conflict ? (
        <div
          className="flex shrink-0 flex-wrap items-center gap-2 border-b border-[var(--line)] bg-[color-mix(in_srgb,var(--wait)_12%,transparent)] px-3 py-2 text-[12.5px]"
          role="alert"
        >
          <Icon name="warn" size={15} className="shrink-0 text-[var(--wait)]" />
          <span className="min-w-0 flex-1 text-[var(--t1)]">
            {open.conflict === "gone"
              ? "This file was deleted on disk. Saving puts it back."
              : "This file changed on disk since you opened it."}
          </span>
          {open.conflict === "gone" ? (
            <button type="button" className="btn sm primary" onClick={onSave}>
              Save it again
            </button>
          ) : (
            <>
              <button type="button" className="btn sm" onClick={onReload} title="Your changes are dropped">
                Reload from disk
              </button>
              <button type="button" className="btn sm danger" onClick={onOverwrite} title="What is on disk is replaced">
                Overwrite
              </button>
            </>
          )}
        </div>
      ) : open && isEnvFile(open.path) && open.committable && !readOnly ? (
        <div className="flex shrink-0 items-center gap-2 border-b border-[var(--line)] px-3 py-1.5 text-[12px] text-[var(--t3)]">
          <Icon name="warn" size={14} className="shrink-0 text-[var(--wait)]" />
          git does not ignore this file: it would be committed.
        </div>
      ) : null}
      {shown.kind === "text" ? (
        <CodeEditor
          key={shown.open.path}
          open={shown.open}
          readOnly={readOnly}
          view={view}
          focus={active}
          onEdit={onEdit}
          onSave={onSave}
        />
      ) : shown.kind === "loading" ? (
        <div className="flex flex-1 items-center justify-center text-[12.5px] text-[var(--t4)]">Opening…</div>
      ) : shown.kind === "blocked" ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
          <Icon name="file" size={28} className="text-[var(--t4)]" />
          <p className="text-[13px] text-[var(--t1)]">
            {baseName(shown.path)} · {formatSize(shown.size)}
          </p>
          <p className="max-w-xs text-[12.5px] text-[var(--t3)]">
            {shown.why === "binary"
              ? "This is not a text file, so it does not open in the editor."
              : "Files over 1 MB do not open in the editor."}
          </p>
        </div>
      ) : shown.kind === "error" ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
          <Icon name="warn" size={24} className="text-[var(--danger)]" />
          <p className="max-w-sm text-[12.5px] text-[var(--t2)]">{shown.message}</p>
        </div>
      ) : null}
    </>
  );
}

type EditorModule = typeof CodeEditorModule;
let editorModule: Promise<EditorModule> | null = null;
const loadEditor = () => (editorModule ??= import("./code-editor"));

/** CodeMirror, loaded the first time a file opens. */
function CodeEditor({
  open,
  readOnly,
  view,
  focus,
  onEdit,
  onSave,
}: {
  open: Open;
  readOnly: boolean;
  view: RefObject<EditorView | null>;
  focus: boolean;
  onEdit: (text: string) => void;
  onSave: () => void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const [failed, setFailed] = useState(false);
  const [ready, setReady] = useState(false);
  const cb = useRef({ onEdit, onSave });
  cb.current = { onEdit, onSave };
  const mod = useRef<EditorModule | null>(null);
  const first = useRef(open.text);

  useEffect(() => {
    let live = true;
    let v: EditorView | null = null;
    loadEditor()
      .then((m) => {
        if (!live || !host.current) return;
        mod.current = m;
        v = m.createEditor(host.current, {
          doc: first.current,
          lang: languageOf(open.path),
          readOnly,
          env: isEnvFile(open.path),
          onChange: (t) => cb.current.onEdit(t),
          onSave: () => cb.current.onSave(),
        });
        view.current = v;
        setReady(true);
        if (focus && !touch) v.focus();
      })
      .catch(() => live && setFailed(true));
    return () => {
      live = false;
      v?.destroy();
      if (view.current === v) view.current = null;
    };
    // One editor per file (the component is keyed by path).
  }, []);

  // A reload from disk, or discarded edits: the text changed from outside.
  useEffect(() => {
    if (ready && view.current && mod.current) mod.current.setText(view.current, open.text);
  }, [open.text, ready, view]);

  if (failed)
    return (
      <div className="flex flex-1 items-center justify-center p-8 text-center text-[12.5px] text-[var(--t3)]">
        The editor did not load. Check the connection and open the file again.
      </div>
    );
  return (
    <div ref={host} className="relative min-h-0 flex-1 overflow-hidden">
      {ready ? null : (
        <div className="absolute inset-0 flex items-center justify-center text-[12.5px] text-[var(--t4)]">Opening…</div>
      )}
    </div>
  );
}

/** A name for a new file or folder, or a new name. */
function NameSheet({
  title,
  where,
  initial = "",
  action,
  onSubmit,
  onClose,
}: {
  title: string;
  where: string;
  initial?: string;
  action: string;
  onSubmit: (name: string) => Promise<unknown>;
  onClose: () => void;
}) {
  const [name, setName] = useState(initial);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    // Select the name without its extension, as file managers do.
    const el = input.current;
    if (!el || !initial) return;
    const dot = initial.lastIndexOf(".");
    el.setSelectionRange(0, dot > 0 ? dot : initial.length);
  }, [initial]);
  const problem = nameProblem(name);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (problem || busy) return setError(problem);
    setBusy(true);
    onSubmit(name.trim())
      .then(onClose)
      .catch((err: Error) => setError(isConflict(err) ? "Something with that name is already there." : err.message))
      .finally(() => setBusy(false));
  };
  return (
    <Sheet title={title} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field
          label="Name"
          hint={
            error ? (
              <span className="c-red">{error}</span>
            ) : (
              <>
                In <span className="font-mono">{where ? where + "/" : "the top folder"}</span>
              </>
            )
          }
        >
          <input
            ref={input}
            value={name}
            onChange={(e) => {
              setName(e.target.value);
              setError(null);
            }}
            className="field font-mono"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            required
          />
        </Field>
        <button type="submit" className="btn primary lg wide" disabled={!name.trim() || busy}>
          {action}
        </button>
      </form>
    </Sheet>
  );
}
