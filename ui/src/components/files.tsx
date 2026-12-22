import { cn } from "../brand";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
  type RefObject,
} from "react";
import type { EditorView } from "@codemirror/view";
import type * as CodeEditorModule from "./code-editor";
import { ApiError } from "../lib/api";
import { useFeedEvent } from "../lib/feed";
import { useReadOnly } from "../lib/me";
import { setLeaveGuard } from "../lib/router";
import { ago, type Project } from "../lib/sessions";
import type { Diff } from "../lib/tasks";
import {
  baseName,
  draftLabel,
  errorCode,
  filesApi,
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
  type ChangeStatus,
  type EnvFile,
  type FilesApi,
  type FilesState,
  type Open,
  type OpenAction,
  type Place,
  type WorkEntry,
} from "../lib/workfiles";
import { ConfirmSheet } from "./dialogs";
import { Icon } from "./icons";
import { MenuButton, type MenuItem } from "./menu";
import { Field, Sheet } from "./sheet";
import { DiffFileView } from "./task-parts";

/** How often an open file is compared with the disk. */
const DISK_MS = 15_000;
/** How long "Saved" stays. */
const SAVED_MS = 2_000;

const touch = typeof matchMedia !== "undefined" && matchMedia("(pointer: coarse)").matches;
const saveKey =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)
    ? "⌘S"
    : "Ctrl+S";

const MARK: Record<ChangeStatus, { letter: string; color: string; label: string }> = {
  added: { letter: "A", color: "var(--green)", label: "new" },
  modified: { letter: "M", color: "var(--wait)", label: "changed" },
  deleted: { letter: "D", color: "var(--danger)", label: "deleted" },
  conflict: { letter: "!", color: "var(--danger)", label: "conflict" },
};

interface Dir {
  entries?: WorkEntry[];
  truncated?: boolean;
  error?: string;
}

type Shown =
  | { kind: "none" }
  | { kind: "loading"; path: string; place: Place }
  | { kind: "text"; open: Open }
  | { kind: "blocked"; path: string; size: number; why: "binary" | "large" }
  | { kind: "error"; path: string; message: string };

type Dialog =
  | { kind: "new"; folder: boolean; dir: string }
  | { kind: "new-env" }
  | { kind: "rename"; path: string; dir: boolean }
  | { kind: "delete"; path: string; dir: boolean; place: Place }
  | { kind: "leave"; then: () => void }
  | { kind: "discard-all" }
  | { kind: "review" }
  | { kind: "apply-env" };

const shownPath = (s: Shown) => (s.kind === "none" ? "" : s.kind === "text" ? s.open.path : s.path);
const inside = (p: string, dir: string) => p === dir || p.startsWith(dir + "/");

/**
 * The project's Files screen: main as a tree and an editor. Edits make a
 * draft that stays until it is reviewed and sent; .env files are kept by
 * Brine, outside git.
 */
export function ProjectFiles({ project, onError }: { project: Project; onError: (m: string) => void }) {
  const api = useMemo(() => filesApi(project.id), [project.id]);
  const readOnly = useReadOnly();
  const [state, setState] = useState<FilesState | null>(null);
  const [failed, setFailed] = useState<{ message: string; code?: string } | null>(null);
  const [envs, setEnvs] = useState<EnvFile[]>([]);
  const [dirs, setDirs] = useState<Record<string, Dir>>({});
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set([""]));
  const [shown, setShown] = useState<Shown>({ kind: "none" });
  const [here, setHere] = useState("");
  const [phoneEditor, setPhoneEditor] = useState(false);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [saving, setSaving] = useState(false);
  const [busy, setBusy] = useState(false);
  const [savedAt, setSavedAt] = useState(0);
  const view = useRef<EditorView | null>(null);

  const open = shown.kind === "text" ? shown.open : null;
  const dirty = !!open && isDirty(open);
  const path = shownPath(shown);
  const changes = useMemo(() => new Map((state?.changes ?? []).map((c) => [c.path, c.status])), [state]);
  const conflicts = state?.changes.filter((c) => c.status === "conflict").length ?? 0;

  const act = useCallback((a: OpenAction) => {
    setShown((s) => (s.kind === "text" ? { kind: "text", open: openReducer(s.open, a) } : s));
  }, []);

  const load = useCallback(
    (dir: string) => {
      api
        .tree(dir)
        .then((r) => setDirs((d) => ({ ...d, [dir]: { entries: sortEntries(r.entries), truncated: r.truncated } })))
        .catch((e: Error) => setDirs((d) => ({ ...d, [dir]: { ...d[dir], error: e.message } })));
    },
    [api],
  );
  const loadEnvs = useCallback(() => {
    if (!readOnly)
      api
        .env()
        .then((r) => setEnvs(r.files))
        .catch(() => {});
  }, [api, readOnly]);
  /** The draft's state; fetchRemote reads main again (slower). */
  const status = useCallback(
    (fetchRemote = false) =>
      api
        .open(fetchRemote)
        .then((s) => {
          setState(s);
          setFailed(null);
          return s;
        })
        .catch((e: Error) => {
          setFailed({ message: e.message, code: errorCode(e) });
          return null;
        }),
    [api],
  );
  const reloadTree = useCallback(() => {
    setDirs((d) => {
      for (const k of Object.keys(d)) load(k);
      return d;
    });
  }, [load]);

  useEffect(() => {
    void status(true).then((s) => s && load(""));
    loadEnvs();
  }, [status, load, loadEnvs]);
  // Another device edited, or the draft was sent.
  useFeedEvent(
    "project.files",
    useCallback(
      (d: unknown) => {
        if ((d as { project_id?: string }).project_id !== project.id) return;
        void status();
        loadEnvs();
      },
      [project.id, status, loadEnvs],
    ),
  );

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
  const reveal = (p: string) => {
    const above: string[] = [];
    for (let d = parentOf(p); d; d = parentOf(d)) above.push(d);
    setExpanded((s) => new Set([...s, ...above]));
    for (const d of above) if (!dirs[d]?.entries) load(d);
  };

  const leaving = (then: () => void) => (dirty ? setDialog({ kind: "leave", then }) : then());

  const openFile = (p: string, place: Place = "git") => {
    if (p === path && shown.kind !== "error") return setPhoneEditor(true);
    leaving(() => {
      setShown({ kind: "loading", path: p, place });
      if (place === "git") setHere(parentOf(p));
      setPhoneEditor(true);
      api
        .read(place, p)
        .then((f) => {
          if (f.too_large || f.size > MAX_EDIT) setShown({ kind: "blocked", path: p, size: f.size, why: "large" });
          else if (f.binary) setShown({ kind: "blocked", path: p, size: f.size, why: "binary" });
          else setShown({ kind: "text", open: opened(f) });
        })
        .catch((e: Error) => setShown({ kind: "error", path: p, message: e.message }));
    });
  };

  const save = useCallback(
    (how: "normal" | "overwrite" = "normal") => {
      if (!open || saving || readOnly) return;
      const text = open.text;
      const version = open.conflict === "gone" ? undefined : how === "overwrite" ? "any" : open.version;
      setSaving(true);
      api
        .save(open.place, open.path, text, version)
        .then((r) => {
          act({ t: "saved", text, version: r.version });
          setSavedAt(Date.now());
          if (open.place === "env") loadEnvs();
          else void status();
        })
        .catch((e: unknown) => {
          if (!isConflict(e)) return onError((e as Error).message);
          return api
            .read(open.place, open.path)
            .then((f) => act({ t: "disk", file: f }))
            .catch(() => act({ t: "disk", file: null }));
        })
        .finally(() => setSaving(false));
    },
    [open, saving, readOnly, api, act, onError, status, loadEnvs],
  );
  const saveRef = useRef(save);
  saveRef.current = save;

  // The open file against the disk: another device may edit it too.
  const openPath = open?.path;
  const openPlace = open?.place;
  useEffect(() => {
    if (!openPath || !openPlace || saving) return;
    const check = () => {
      if (document.visibilityState !== "visible") return;
      api
        .read(openPlace, openPath)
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
  }, [openPath, openPlace, saving, api, act]);

  // Unsaved edits (in the editor, not yet in the draft) ask before leaving.
  useEffect(() => {
    if (!dirty) return;
    const before = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener("beforeunload", before);
    setLeaveGuard(() => confirm("Leave without saving your changes to the file?"));
    return () => {
      window.removeEventListener("beforeunload", before);
      setLeaveGuard(null);
    };
  }, [dirty]);

  useEffect(() => {
    if (!savedAt) return;
    const id = setTimeout(() => setSavedAt(0), SAVED_MS);
    return () => clearTimeout(id);
  }, [savedAt]);

  const run = (f: () => Promise<unknown>) => {
    setBusy(true);
    f()
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  /** After the draft moved under the editor (bring in, discard, resolve). */
  const afterDraft = (s: FilesState) => {
    setState(s);
    reloadTree();
    if (open && !isDirty(open))
      api
        .read(open.place, open.path)
        .then((f) => setShown({ kind: "text", open: opened(f) }))
        .catch(() => setShown({ kind: "none" }));
  };

  // ---- changes to the tree
  const create = async (name: string, folder: boolean, dir: string) => {
    const p = joinPath(dir, name.trim().replace(/\/+$/, ""));
    if (isEnvFile(p) && !folder) {
      await api.save("env", p, "");
      loadEnvs();
      return openFile(p, "env");
    }
    const parts = p.split("/");
    for (let i = 1; i < parts.length; i++)
      await api.mkdir(parts.slice(0, i).join("/")).catch((e: unknown) => {
        if (!isConflict(e)) throw e;
      });
    if (folder) await api.mkdir(p);
    else await api.save("git", p, "");
    load(dir);
    reveal(p);
    void status();
    if (folder) {
      setExpanded((s) => new Set([...s, p]));
      load(p);
      setHere(p);
    } else openFile(p);
  };

  const rename = async (from: string, name: string) => {
    const to = joinPath(parentOf(from), name.trim());
    if (to === from) return;
    await api.move(from, to);
    load(parentOf(from));
    void status();
    setShown((s) => {
      const sp = shownPath(s);
      if (!sp || !inside(sp, from)) return s;
      const np = to + sp.slice(from.length);
      return s.kind === "text" ? { kind: "text", open: { ...s.open, path: np } } : { ...s, path: np };
    });
    setExpanded((s) => new Set([...s].map((d) => (inside(d, from) ? to + d.slice(from.length) : d))));
    setDirs((d) => Object.fromEntries(Object.entries(d).filter(([k]) => !inside(k, from))));
  };

  const remove = (p: string, place: Place) =>
    run(async () => {
      await api.remove(place, p);
      if (place === "env") loadEnvs();
      else {
        load(parentOf(p));
        void status();
      }
      if (path && inside(path, p)) {
        setShown({ kind: "none" });
        setPhoneEditor(false);
      }
    });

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
    ...(!dir && changes.has(p)
      ? [
          {
            label: "Discard my change",
            icon: "restore" as const,
            onSelect: () => run(() => api.discard(p).then(afterDraft)),
          },
        ]
      : []),
    { label: "Rename", onSelect: () => leaving(() => setDialog({ kind: "rename", path: p, dir })) },
    {
      label: "Delete",
      icon: "trash",
      danger: true,
      onSelect: () => setDialog({ kind: "delete", path: p, dir, place: "git" }),
    },
  ];

  const hoverMenu = (node: ReactNode) => (
    <span className={cn("shrink-0", !touch && "opacity-0 group-hover:opacity-100 focus-within:opacity-100")}>
      {node}
    </span>
  );

  const row = (o: {
    key: string;
    depth: number;
    label: string;
    icon: ReactNode;
    current: boolean;
    onClick: () => void;
    title?: string;
    dim?: boolean;
    expanded?: boolean;
    mark?: ReactNode;
    menu?: ReactNode;
  }) => (
    <div
      key={o.key}
      className={cn(
        "group flex items-center pr-1 transition-colors",
        o.current ? "bg-[rgb(var(--ink)/0.08)]" : "hover:bg-[rgb(var(--ink)/0.04)]",
      )}
    >
      <button
        type="button"
        role="treeitem"
        aria-expanded={o.expanded}
        aria-selected={o.current}
        className={cn(
          "flex min-w-0 flex-1 items-center gap-1.5 text-left text-[12.5px]",
          touch ? "py-2.5" : "py-[5px]",
          o.current ? "text-[var(--t1)]" : "text-[var(--t2)]",
          o.dim && "opacity-45",
        )}
        style={{ paddingLeft: 8 + o.depth * 14 }}
        title={o.title}
        onClick={o.onClick}
      >
        <span
          className={cn("inline-flex w-3.5 shrink-0 text-[var(--t4)] transition-transform", o.expanded && "rotate-90")}
        >
          {o.expanded !== undefined ? <Icon name="chevron" size={12} /> : null}
        </span>
        {o.icon}
        <span className="truncate">{o.label}</span>
        {o.mark}
      </button>
      {o.menu}
    </div>
  );

  const markOf = (p: string, isCurrent: boolean): ReactNode => {
    const st = changes.get(p);
    return (
      <>
        {isCurrent && dirty ? (
          <i className="ml-1 size-1.5 shrink-0 rounded-full bg-[var(--wait)]" aria-label="unsaved" />
        ) : null}
        {st ? (
          <span
            className="ml-auto shrink-0 pr-1 font-mono text-[10.5px] font-semibold"
            style={{ color: MARK[st].color }}
            title={MARK[st].label}
            aria-label={MARK[st].label}
          >
            {MARK[st].letter}
          </span>
        ) : null}
      </>
    );
  };

  const tree = (dir: string, depth: number): ReactNode => {
    const d = dirs[dir];
    const pad = { paddingLeft: 30 + depth * 14 };
    if (!d?.entries)
      return d?.error ? (
        <div className="py-1.5 text-[12px] text-[var(--danger)]" style={pad}>
          {d.error}
        </div>
      ) : (
        <div className="py-1.5 text-[12px] text-[var(--t4)]" style={pad}>
          Loading…
        </div>
      );
    if (!d.entries.length && depth > 0)
      return (
        <div className="py-1 text-[12px] text-[var(--t4)] italic" style={pad}>
          empty
        </div>
      );
    return (
      <>
        {d.entries.map((e) => {
          const p = joinPath(dir, e.name);
          const isOpen = !!e.dir && expanded.has(p);
          const heavy = !!e.dir && isHeavy(e.name);
          const current = !e.dir && p === path;
          return (
            <div key={p} role="none">
              {row({
                key: p,
                depth,
                label: e.name + (e.link ? " ↗" : ""),
                icon: <Icon name={e.dir ? "folder" : "file"} size={14} className="shrink-0 text-[var(--t4)]" />,
                current,
                expanded: e.dir ? isOpen : undefined,
                dim: heavy,
                title: heavy ? `${e.name}: made by tools, usually not edited by hand` : p,
                onClick: () => (e.dir ? toggle(p) : openFile(p)),
                mark: e.dir ? null : markOf(p, current),
                menu: readOnly
                  ? null
                  : hoverMenu(<MenuButton label={`Actions for ${e.name}`} items={rowMenu(p, !!e.dir)} size={24} />),
              })}
              {isOpen ? tree(p, depth + 1) : null}
            </div>
          );
        })}
        {d.truncated ? (
          <div className="py-1 text-[11.5px] text-[var(--t4)]" style={pad}>
            Only the first 2000 entries
          </div>
        ) : null}
      </>
    );
  };

  const deleted = (state?.changes ?? []).filter((c) => c.status === "deleted");
  const small = { width: 24, height: 24 };

  const list = (
    <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain pb-4" role="tree" aria-label="Files">
      {readOnly ? null : (
        <section className="border-b border-[var(--line)] pt-2 pb-2" aria-label="Project files outside git">
          <div className="flex items-center gap-1 pr-1.5 pl-3">
            <Icon name="lock" size={13} className="text-[var(--t4)]" />
            <span className="label flex-1" title="Brine keeps them for the project, encrypted; new sessions get a copy">
              Outside git
            </span>
            {envs.length ? (
              <button
                type="button"
                className="icon-btn"
                style={small}
                aria-label="Apply to open sessions"
                title="Apply to open sessions"
                onClick={() => setDialog({ kind: "apply-env" })}
              >
                <Icon name="refresh" size={13} />
              </button>
            ) : null}
            <button
              type="button"
              className="icon-btn"
              style={small}
              aria-label="New .env file"
              title="New .env file"
              onClick={() => setDialog({ kind: "new-env" })}
            >
              <Icon name="plus" size={14} />
            </button>
          </div>
          {envs.length ? (
            envs.map((f) =>
              row({
                key: "env:" + f.path,
                depth: 0,
                label: f.path,
                icon: <Icon name="key" size={14} className="shrink-0 text-[var(--t4)]" />,
                current: f.path === path,
                title: `${f.path} · kept by Brine, never in git`,
                onClick: () => openFile(f.path, "env"),
                mark: <span className="ml-auto shrink-0 pr-1 text-[10.5px] text-[var(--t4)]">{f.vars}</span>,
                menu: hoverMenu(
                  <MenuButton
                    label={`Actions for ${f.path}`}
                    size={24}
                    items={[
                      {
                        label: "Delete",
                        icon: "trash",
                        danger: true,
                        onSelect: () => setDialog({ kind: "delete", path: f.path, dir: false, place: "env" }),
                      },
                    ]}
                  />,
                ),
              }),
            )
          ) : (
            <p className="px-4 pt-1 text-[11.5px] leading-snug text-[var(--t4)]">
              .env files you add here stay out of git. Each new session gets a copy.
            </p>
          )}
        </section>
      )}
      <div className="flex h-9 items-center gap-1 pr-1.5 pl-3">
        <Icon name="branch" size={13} className="text-[var(--t4)]" />
        <span className="label flex-1 truncate">{state?.default ?? "main"}</span>
        {readOnly ? null : (
          <>
            <button
              type="button"
              className="icon-btn"
              style={small}
              aria-label="New file"
              title={`New file in ${here || "the top folder"}`}
              onClick={() => setDialog({ kind: "new", folder: false, dir: here })}
            >
              <Icon name="file" size={14} />
            </button>
            <button
              type="button"
              className="icon-btn"
              style={small}
              aria-label="New folder"
              title={`New folder in ${here || "the top folder"}`}
              onClick={() => setDialog({ kind: "new", folder: true, dir: here })}
            >
              <Icon name="folder" size={14} />
            </button>
          </>
        )}
        <button
          type="button"
          className="icon-btn"
          style={small}
          aria-label="Refresh"
          title="Read main again"
          onClick={() => void status(true).then(reloadTree)}
        >
          <Icon name="refresh" size={14} />
        </button>
      </div>
      {tree("", 0)}
      {deleted.length ? (
        <div className="mt-2 border-t border-[var(--line)] pt-2">
          <p className="label px-3 pb-1">Deleted in the draft</p>
          {deleted.map((c) =>
            row({
              key: "del:" + c.path,
              depth: 0,
              label: c.path,
              icon: <Icon name="file" size={14} className="shrink-0 text-[var(--t4)]" />,
              current: false,
              onClick: () => {},
              dim: true,
              mark: markOf(c.path, false),
              menu: readOnly ? null : (
                <MenuButton
                  label={`Actions for ${c.path}`}
                  size={24}
                  items={[
                    {
                      label: "Bring it back",
                      icon: "restore",
                      onSelect: () => run(() => api.discard(c.path).then(afterDraft)),
                    },
                  ]}
                />
              ),
            }),
          )}
        </div>
      ) : null}
    </div>
  );

  if (failed && !state)
    return failed.code === "no_remote" ? (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
        <Icon name="branch" size={24} className="text-[var(--t3)]" />
        <h2 className="text-[15px] font-semibold">{project.name} has no remote yet</h2>
        <p className="max-w-md text-[13px] text-[var(--t2)]">
          This screen edits main on the project's remote and sends changes there, so it needs an origin, such as a
          GitHub repository. In the project's folder, add one and push your branch, then check again:
        </p>
        <pre className="max-w-full overflow-x-auto rounded-md border border-[var(--line)] bg-[var(--bg)] px-3 py-2 text-left font-mono text-[12px] text-[var(--t2)]">
          cd {project.host_path}
          {"\n"}git remote add origin &lt;url&gt;
          {"\n"}git push -u origin &lt;branch&gt;
        </pre>
        <p className="max-w-md text-[12px] text-[var(--t3)]">Until then, a session works on the folder's own code.</p>
        <button type="button" className="btn" onClick={() => void status(true).then((s) => s && load(""))}>
          Check again
        </button>
      </div>
    ) : (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
        <Icon name="warn" size={24} className="text-[var(--wait)]" />
        <p className="max-w-md text-[13px] text-[var(--t2)]">{failed.message}</p>
        <button type="button" className="btn" onClick={() => void status(true).then((s) => s && load(""))}>
          Try again
        </button>
      </div>
    );

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <DraftBar
        state={state}
        readOnly={readOnly}
        busy={busy}
        dirty={dirty}
        onReview={() => setDialog({ kind: "review" })}
        onDiscard={() => setDialog({ kind: "discard-all" })}
        onBringIn={() => run(() => api.bringIn().then(afterDraft))}
      />
      <div className="flex min-h-0 flex-1 overflow-hidden border-t border-[var(--line)] bg-[var(--editor-bg)] lg:rounded-[var(--r-lg)] lg:border">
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
            conflicts={conflicts}
            view={view}
            onBack={() => setPhoneEditor(false)}
            onEdit={(text) => act({ t: "edit", text })}
            onSave={() => saveRef.current()}
            onReload={() => act({ t: "reload" })}
            onOverwrite={() => save("overwrite")}
            onTake={(side) => open && run(() => api.resolve(open.path, side).then(afterDraft))}
            onApplyEnv={() => setDialog({ kind: "apply-env" })}
            onClose={() =>
              leaving(() => {
                setShown({ kind: "none" });
                setPhoneEditor(false);
              })
            }
          />
        </section>
      </div>

      {dialog?.kind === "new" || dialog?.kind === "new-env" ? (
        <NameSheet
          title={dialog.kind === "new-env" ? "New .env file" : dialog.folder ? "New folder" : "New file"}
          where={dialog.kind === "new-env" ? "" : dialog.dir}
          initial={dialog.kind === "new-env" ? ".env" : ""}
          hint={
            dialog.kind === "new-env"
              ? "Kept by Brine for the project, encrypted, never in git. A path such as apps/web/.env.local works too."
              : undefined
          }
          action="Create"
          check={(n) => (dialog.kind === "new-env" && !isEnvFile(n) ? "Name it .env or .env.something." : null)}
          onSubmit={(n) => create(n, dialog.kind === "new" && dialog.folder, dialog.kind === "new" ? dialog.dir : "")}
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
            dialog.place === "env"
              ? `Brine forgets ${dialog.path} for this project. Sessions that already have it keep their copy.`
              : dialog.dir
                ? `The folder ${dialog.path} and everything in it leave the draft. Nothing changes on main until you send.`
                : `${dialog.path} leaves the draft. Nothing changes on main until you send.`
          }
          action="Delete"
          danger
          onConfirm={() => remove(dialog.path, dialog.place)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "discard-all" ? (
        <ConfirmSheet
          title="Discard the draft?"
          body="Every change not sent goes away, and the files are main's again."
          action="Discard all changes"
          danger
          onConfirm={() => run(() => api.discard().then(afterDraft))}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "apply-env" ? (
        <ApplyEnvSheet api={api} onClose={() => setDialog(null)} onError={onError} />
      ) : dialog?.kind === "review" && state ? (
        <ReviewSheet
          api={api}
          state={state}
          onSent={(s) => {
            setState(s);
            reloadTree();
          }}
          onBringIn={() => {
            setDialog(null);
            run(() => api.bringIn().then(afterDraft));
          }}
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
                api
                  .save(open.place, open.path, text, open.conflict === "gone" ? undefined : open.version)
                  .then((r) => {
                    act({ t: "saved", text, version: r.version });
                    void status();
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
      ) : null}
    </div>
  );
}

/** The draft: how many changes wait, and what to do with them. */
export function DraftBar({
  state,
  readOnly,
  busy,
  dirty,
  onReview,
  onDiscard,
  onBringIn,
}: {
  state: FilesState | null;
  readOnly: boolean;
  busy: boolean;
  dirty: boolean;
  onReview: () => void;
  onDiscard: () => void;
  onBringIn: () => void;
}) {
  const n = state?.changes.length ?? 0;
  const conflicts = state?.changes.filter((c) => c.status === "conflict").length ?? 0;
  const behind = state?.behind ?? 0;
  const main = state?.default ?? "main";
  return (
    <div className="flex shrink-0 flex-col gap-2 px-3 pb-2 lg:px-0" data-testid="draft-bar">
      <div className="flex min-h-8 flex-wrap items-center gap-2">
        {n ? (
          <span className="chip waiting" role="status">
            <i className="dot" />
            {draftLabel(n)}
          </span>
        ) : (
          <span className="text-[12.5px] text-[var(--t3)]" role="status">
            {state ? `Up to date with ${main}` : "Reading main…"}
          </span>
        )}
        {state?.sent ? (
          <span className="truncate text-[11.5px] text-[var(--t4)]" title={state.sent.title}>
            {state.sent.pr ? (
              <a className="underline" href={state.sent.pr} target="_blank" rel="noreferrer">
                Pull request
              </a>
            ) : (
              `Sent to ${state.sent.to}`
            )}{" "}
            · {ago(state.sent.at)}
          </span>
        ) : null}
        <span className="flex-1" />
        {readOnly || !n ? null : (
          <>
            <button type="button" className="btn sm ghost" disabled={busy} onClick={onDiscard}>
              Discard
            </button>
            <button
              type="button"
              className="btn sm primary"
              disabled={busy || conflicts > 0 || dirty}
              title={
                dirty
                  ? "Save the open file first"
                  : conflicts
                    ? "Solve the conflicts first"
                    : `Review and send to ${main}`
              }
              onClick={onReview}
            >
              <Icon name="branch" size={14} /> {`Ask for ${main}`}
            </button>
          </>
        )}
      </div>
      {behind > 0 && !readOnly ? (
        <div
          className="flex flex-wrap items-center gap-2 rounded-[var(--r-md)] border border-[var(--line)] bg-[color-mix(in_srgb,var(--wait)_10%,transparent)] px-3 py-2 text-[12.5px]"
          role="alert"
        >
          <Icon name="warn" size={15} className="shrink-0 text-[var(--wait)]" />
          <span className="min-w-0 flex-1 text-[var(--t1)]">
            {behind === 1 ? `${main} has 1 new commit.` : `${main} has ${behind} new commits.`}{" "}
            {n ? "Bring them into your draft before sending." : ""}
          </span>
          <button type="button" className="btn sm" disabled={busy} onClick={onBringIn}>
            Bring them in
          </button>
        </div>
      ) : null}
      {conflicts > 0 ? (
        <div
          className="flex items-center gap-2 rounded-[var(--r-md)] border border-[var(--line)] bg-[color-mix(in_srgb,var(--danger)_10%,transparent)] px-3 py-2 text-[12.5px] text-[var(--t1)]"
          role="alert"
        >
          <Icon name="warn" size={15} className="shrink-0 text-[var(--danger)]" />
          {conflicts === 1
            ? `1 file changed both on ${main} and in your draft. Solve it before sending.`
            : `${conflicts} files changed both on ${main} and in your draft. Solve them before sending.`}
        </div>
      ) : null}
      {state?.fetch_error ? <p className="text-[11.5px] text-[var(--t4)]">{state.fetch_error}</p> : null}
    </div>
  );
}

/** The review: the draft's diff, a commit message, and Send. */
function ReviewSheet({
  api,
  state,
  onSent,
  onBringIn,
  onClose,
}: {
  api: FilesApi;
  state: FilesState;
  onSent: (s: FilesState) => void;
  onBringIn: () => void;
  onClose: () => void;
}) {
  const [diff, setDiff] = useState<Diff | null>(null);
  const [openFiles, setOpenFiles] = useState<ReadonlySet<string>>(new Set());
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<{ code?: string; message: string } | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const main = state.default;
  useEffect(() => {
    api
      .diff()
      .then((d) => {
        setDiff(d);
        if (d.files.length <= 3) setOpenFiles(new Set(d.files.map((f) => f.path)));
      })
      .catch((e: Error) => setProblem({ message: e.message }));
  }, [api]);

  const send = (asBranch: boolean) => (e?: FormEvent) => {
    e?.preventDefault();
    if (!message.trim() || busy) return;
    setBusy(true);
    setProblem(null);
    api
      .send(message, asBranch)
      .then(async (sent) => {
        setDone(
          sent.pr
            ? `Sent as ${sent.branch ?? "a branch"}, with a pull request.`
            : sent.branch
              ? `Pushed ${sent.branch}. The pull request was not opened.`
              : `Sent to ${main}. Open sessions of this project show that it has news.`,
        );
        onSent(await api.open(false));
      })
      .catch((err: Error) => setProblem({ code: errorCode(err), message: err.message }))
      .finally(() => setBusy(false));
  };

  return (
    <Sheet title={done ? "Sent" : `Ask for ${main}`} onClose={onClose} wide>
      {done ? (
        <div className="space-y-4">
          <p className="text-[13px] text-[var(--t2)]">{done}</p>
          <button type="button" className="btn primary lg wide" onClick={onClose}>
            Done
          </button>
        </div>
      ) : (
        <form onSubmit={send(false)} className="space-y-4">
          {diff ? (
            <ul className="card divide max-h-[45dvh] overflow-auto">
              {diff.files.map((f) => (
                <DiffFileView
                  key={f.path}
                  f={f}
                  open={openFiles.has(f.path)}
                  onToggle={() =>
                    setOpenFiles((s) => {
                      const n = new Set(s);
                      if (n.has(f.path)) n.delete(f.path);
                      else n.add(f.path);
                      return n;
                    })
                  }
                />
              ))}
            </ul>
          ) : (
            <p className="text-[12.5px] text-[var(--t4)]">Reading the changes…</p>
          )}
          <Field
            label="Commit message"
            hint={`The commit is in your name. A secret scan runs before it goes to ${main}.`}
          >
            <textarea
              className="field min-h-20 font-mono text-[12.5px]"
              value={message}
              placeholder="Update the settings"
              onChange={(e) => setMessage(e.target.value)}
              maxLength={8000}
              required
            />
          </Field>
          {problem ? (
            <div className="rounded-[var(--r-md)] border border-[var(--line)] px-3 py-2.5 text-[12.5px]" role="alert">
              <p className="c-red whitespace-pre-wrap">
                {problem.code === "protected"
                  ? `${main} does not take direct pushes. Send the draft as a branch and open a pull request instead.`
                  : problem.code === "behind"
                    ? `${main} has new commits. Bring them into your draft first.`
                    : problem.message}
              </p>
              {problem.code === "protected" ? (
                <button type="button" className="btn primary mt-2.5" disabled={busy} onClick={send(true)}>
                  Send as a branch and open a pull request
                </button>
              ) : problem.code === "behind" ? (
                <button type="button" className="btn mt-2.5" onClick={onBringIn}>
                  Bring them in
                </button>
              ) : null}
            </div>
          ) : null}
          <button
            type="submit"
            className={cn("btn lg wide", problem?.code === "protected" ? "ghost" : "primary")}
            disabled={!message.trim() || busy || !diff}
          >
            {busy ? "Sending…" : `Send to ${main}`}
          </button>
        </form>
      )}
    </Sheet>
  );
}

/** Puts the project's .env files in its open sessions. */
function ApplyEnvSheet({
  api,
  onClose,
  onError,
}: {
  api: FilesApi;
  onClose: () => void;
  onError: (m: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<string[] | null>(null);
  return (
    <Sheet title="Apply to open sessions" onClose={onClose}>
      {result ? (
        <div className="space-y-4">
          <ul className="space-y-1 text-[12.5px] text-[var(--t2)]">
            {result.length ? result.map((l) => <li key={l}>{l}</li>) : <li>No session of this project is running.</li>}
          </ul>
          <button type="button" className="btn primary lg wide" onClick={onClose}>
            Done
          </button>
        </div>
      ) : (
        <>
          <p className="mb-5 text-[13px] leading-relaxed text-[var(--t2)]">
            The running sessions of this project get these .env files, replacing theirs. New sessions get them anyway.
          </p>
          <button
            type="button"
            className="btn primary lg wide"
            disabled={busy}
            onClick={() => {
              setBusy(true);
              api
                .applyEnv()
                .then((r) =>
                  setResult(
                    r.sessions.map((s) =>
                      s.error
                        ? `${s.session}: ${s.error}`
                        : s.failed
                          ? `${s.session}: ${Object.entries(s.failed)
                              .map(([k, v]) => `${k} (${v})`)
                              .join(", ")}`
                          : `${s.session}: done`,
                    ),
                  ),
                )
                .catch((e: Error) => onError(e.message))
                .finally(() => setBusy(false));
            }}
          >
            {busy ? "Applying…" : "Apply"}
          </button>
        </>
      )}
    </Sheet>
  );
}

function EditorSide({
  shown,
  dirty,
  saving,
  saved,
  readOnly,
  conflicts,
  view,
  onBack,
  onEdit,
  onSave,
  onReload,
  onOverwrite,
  onTake,
  onApplyEnv,
  onClose,
}: {
  shown: Shown;
  dirty: boolean;
  saving: boolean;
  saved: boolean;
  readOnly: boolean;
  conflicts: number;
  view: RefObject<EditorView | null>;
  onBack: () => void;
  onEdit: (text: string) => void;
  onSave: () => void;
  onReload: () => void;
  onOverwrite: () => void;
  onTake: (side: "mine" | "main") => void;
  onApplyEnv: () => void;
  onClose: () => void;
}) {
  if (shown.kind === "none")
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
        <Icon name="file" size={28} className="text-[var(--t4)]" />
        <p className="text-[13px] text-[var(--t2)]">Pick a file to open it</p>
        <p className="max-w-sm text-[12px] text-[var(--t4)]">
          {readOnly
            ? "This device can only view."
            : conflicts
              ? "Files marked ! have conflicts to solve."
              : `Edits make a draft that goes to main only when you send it. ${saveKey} saves.`}
        </p>
      </div>
    );
  const path = shownPath(shown);
  const open = shown.kind === "text" ? shown.open : null;
  const env = open?.place === "env" || (shown.kind === "loading" && shown.place === "env");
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
        {env ? (
          <span className="chip max-sm:hidden" title="Kept by Brine for the project, encrypted. Never in git.">
            <Icon name="lock" size={11} /> outside git
          </span>
        ) : null}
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
        <Banner tone="wait">
          <span className="min-w-0 flex-1 text-[var(--t1)]">
            {open.conflict === "gone"
              ? "This file was deleted meanwhile. Saving puts it back."
              : "This file changed since you opened it."}
          </span>
          {open.conflict === "gone" ? (
            <button type="button" className="btn sm primary" onClick={onSave}>
              Save it again
            </button>
          ) : (
            <>
              <button type="button" className="btn sm" onClick={onReload} title="Your changes are dropped">
                Reload
              </button>
              <button
                type="button"
                className="btn sm danger"
                onClick={onOverwrite}
                title="The other version is replaced"
              >
                Overwrite
              </button>
            </>
          )}
        </Banner>
      ) : open?.conflicted && !readOnly ? (
        <Banner tone="danger">
          <span className="min-w-0 flex-1 text-[var(--t1)]">
            Changed on main and in your draft. Edit between the markers and save, or take one side.
          </span>
          <button type="button" className="btn sm" onClick={() => onTake("mine")}>
            Take mine
          </button>
          <button type="button" className="btn sm" onClick={() => onTake("main")}>
            Take main&rsquo;s
          </button>
        </Banner>
      ) : env && open && !readOnly ? (
        <Banner tone="none">
          <Icon name="lock" size={13} className="shrink-0 text-[var(--t4)]" />
          <span className="min-w-0 flex-1 text-[var(--t3)]">Kept by Brine, never in git. New sessions get a copy.</span>
          <button type="button" className="btn sm ghost" onClick={onApplyEnv}>
            Apply to open sessions
          </button>
        </Banner>
      ) : null}
      {shown.kind === "text" ? (
        <CodeEditor
          key={shown.open.place + shown.open.path}
          open={shown.open}
          readOnly={readOnly}
          view={view}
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

function Banner({ tone, children }: { tone: "wait" | "danger" | "none"; children: ReactNode }) {
  return (
    <div
      className={cn(
        "flex shrink-0 flex-wrap items-center gap-2 border-b border-[var(--line)] px-3 py-2 text-[12.5px]",
        tone === "wait" && "bg-[color-mix(in_srgb,var(--wait)_12%,transparent)]",
        tone === "danger" && "bg-[color-mix(in_srgb,var(--danger)_10%,transparent)]",
      )}
      role={tone === "none" ? undefined : "alert"}
    >
      {tone === "none" ? null : (
        <Icon
          name="warn"
          size={15}
          className={cn("shrink-0", tone === "wait" ? "text-[var(--wait)]" : "text-[var(--danger)]")}
        />
      )}
      {children}
    </div>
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
  onEdit,
  onSave,
}: {
  open: Open;
  readOnly: boolean;
  view: RefObject<EditorView | null>;
  onEdit: (text: string) => void;
  onSave: () => void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const [failed, setFailed] = useState(false);
  const [ready, setReady] = useState(false);
  const cb = useRef({ onEdit, onSave });
  cb.current = { onEdit, onSave };
  const mod = useRef<EditorModule | null>(null);
  // One editor per file (the component is keyed by path): what it starts with.
  const init = useRef({ doc: open.text, path: open.path, readOnly });

  useEffect(() => {
    let live = true;
    let v: EditorView | null = null;
    const { doc, path, readOnly: ro } = init.current;
    loadEditor()
      .then((m) => {
        if (!live || !host.current) return;
        mod.current = m;
        v = m.createEditor(host.current, {
          doc,
          lang: languageOf(path),
          readOnly: ro,
          env: isEnvFile(path),
          onChange: (t) => cb.current.onEdit(t),
          onSave: () => cb.current.onSave(),
        });
        view.current = v;
        setReady(true);
        if (!touch) v.focus();
      })
      .catch(() => live && setFailed(true));
    return () => {
      live = false;
      v?.destroy();
      if (view.current === v) view.current = null;
    };
  }, [view]);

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
  hint,
  action,
  check,
  onSubmit,
  onClose,
}: {
  title: string;
  where: string;
  initial?: string;
  hint?: string;
  action: string;
  check?: (name: string) => string | null;
  onSubmit: (name: string) => Promise<unknown>;
  onClose: () => void;
}) {
  const [name, setName] = useState(initial);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const el = input.current;
    if (!el || !initial) return;
    const dot = initial.lastIndexOf(".");
    if (dot > 0) el.setSelectionRange(0, dot);
    else el.setSelectionRange(initial.length, initial.length);
  }, [initial]);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const problem = nameProblem(name) ?? check?.(name.trim()) ?? null;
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
            ) : hint ? (
              hint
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
