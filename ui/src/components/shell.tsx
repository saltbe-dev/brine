import { cn } from "../brand";
import { useEffect, useState, useSyncExternalStore, type CSSProperties, type ReactNode } from "react";
import { api, type Autonomy } from "../lib/api";
import { useAgentInfo } from "../lib/agent";
import { useFeed } from "../lib/feed";
import { filesPath, navigate, viewPath, type Route, type View } from "../lib/router";
import {
  AGENT_PROJECT,
  userProjects,
  userSessions,
  chipOf,
  CLI_LABEL,
  folderOf,
  folderScope,
  formatBytes,
  type Folder,
  type Project,
  type Session,
} from "../lib/sessions";
import { BrineCube, CliCube } from "./cli-cube";
import { AddProjectSheet, FolderNameSheet, MoveSheet, NewSessionSheet } from "./dialogs";
import { Icon, type IconName } from "./icons";
import { MenuButton } from "./menu";
import { ProjectSettingsSheet } from "./project-settings";
import { NewTaskSheet } from "./new-task";
import { useTasks, waitingOnYou } from "../lib/tasks";
import { useMemoryOn } from "../lib/memory";
import { useReadOnly } from "../lib/me";
import { dock, useDock } from "../lib/brine-dock";
import { useUpdate } from "../lib/update";
import { VicentNav } from "./vicent";
import { ChipNav } from "./chip-tab";
import { GunterNav } from "./gunter";
import { useChipActive } from "./chip";

// ---------- search (shared by the sidebar and the session list) ----------

let query = "";
const qListeners = new Set<() => void>();
export function setQuery(q: string): void {
  query = q;
  qListeners.forEach((l) => l());
}
export function useQuery(): string {
  return useSyncExternalStore(
    (l) => {
      qListeners.add(l);
      return () => qListeners.delete(l);
    },
    () => query,
  );
}

/** Trash count and what "Clean up" could free, refreshed as sessions change. */
function useHousekeeping(): { trash: number; reclaim: number } {
  const { sessions } = useFeed();
  const [v, setV] = useState({ trash: 0, reclaim: 0 });
  const n = sessions.size;
  useEffect(() => {
    let live = true;
    const load = () =>
      Promise.all([api.trash(), api.storage()])
        .then(([t, u]) => live && setV({ trash: t.length, reclaim: u.trash }))
        .catch(() => {});
    void load();
    const t = setInterval(() => void load(), 60_000);
    return () => {
      live = false;
      clearInterval(t);
    };
  }, [n]);
  return v;
}

type Dialog =
  | { kind: "new-folder"; parent?: Folder }
  | { kind: "rename-folder"; folder: Folder }
  | { kind: "move-project"; project: Project }
  | { kind: "project-settings"; project: Project }
  | { kind: "add-project" }
  | { kind: "new-session"; project: string }
  | { kind: "new-task"; project: string };

const same = (route: Route, v: View) => route.name === "sessions" && JSON.stringify(route.view) === JSON.stringify(v);

function Nav({
  icon,
  lead,
  label,
  current,
  onClick,
  right,
  indent,
}: {
  icon?: IconName;
  lead?: ReactNode;
  label: string;
  current?: boolean;
  onClick: () => void;
  right?: ReactNode;
  indent?: boolean;
}) {
  return (
    <button
      type="button"
      className={cn("nav", indent && "pl-2")}
      aria-current={current ? "page" : undefined}
      onClick={onClick}
    >
      {icon ? <Icon name={icon} /> : lead}
      <span className="trunc">{label}</span>
      {right}
    </button>
  );
}

const ORDER = { waiting: 0, working: 1, starting: 2, done: 3 } as Record<string, number>;

/** The agents running in a folder, always listed under it with what each is doing. */
function LiveRows({ list, current, go }: { list: Session[]; current: string | null; go: (path: string) => void }) {
  if (!list.length) return null;
  const rows = list
    .map((s) => ({ s, chip: chipOf(s) }))
    .sort((a, b) => (ORDER[a.chip.kind] ?? 9) - (ORDER[b.chip.kind] ?? 9) || a.s.name.localeCompare(b.s.name));
  return (
    <ul className="live-rows">
      {rows.map(({ s, chip }, i) => (
        <li key={s.id} className="list-item-in" style={{ "--i": i } as CSSProperties}>
          <button
            type="button"
            className={cn("lrow", chip.kind)}
            aria-current={s.name === current ? "page" : undefined}
            title={`${s.name} · ${CLI_LABEL[s.cli]} · ${s.project} · ${chip.label}`}
            onClick={() => go(`/s/${encodeURIComponent(s.name)}`)}
          >
            <CliCube cli={s.cli} status={s.status} size={14} />
            <span className="trunc">{s.name}</span>
            <span className="lstate">
              <i />
              {chip.label}
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
}

export function Sidebar({
  route,
  onNavigate,
  onError,
}: {
  route: Route;
  onNavigate?: () => void;
  onError: (m: string) => void;
}) {
  const update = useUpdate();
  const { sessions, projects, folders, connected } = useFeed();
  // Brine's own workspace is not a project of the person's.
  const shown = userProjects(projects);
  const q = useQuery();
  const { trash, reclaim } = useHousekeeping();
  const { tasks, unavailable: noTasks } = useTasks();
  const taskBadge = waitingOnYou(tasks);
  const memoryOn = useMemoryOn();
  // While Chip is the memory, its tab is where memory is: Brine's own stays out of the menu.
  const chipOn = useChipActive();
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const docked = useDock().open;
  const readOnly = useReadOnly();
  const go = (path: string) => {
    navigate(path);
    onNavigate?.();
  };
  const list = userSessions(sessions);
  const live = list.filter((s) => s.status === "running").length;
  const count = (id: string) => {
    if (!id) return list.filter((s) => !folderOf(s, projects)).length;
    const scope = folderScope(id, folders);
    return list.filter((s) => scope.has(folderOf(s, projects))).length;
  };
  const top = folders.filter((f) => !f.parent_id);
  // Running agents, by the folder they show under (Brine's own machine lives in its panel).
  const liveIn = new Map<string, Session[]>();
  for (const s of list) {
    if ((s.status !== "running" && s.status !== "creating") || (s.project === AGENT_PROJECT && s.cli === "shell"))
      continue;
    const f = folderOf(s, projects);
    liveIn.set(f, [...(liveIn.get(f) ?? []), s]);
  }
  const here = route.name === "terminal" ? route.session : null;
  const rowsOf = (id: string) => <LiveRows list={liveIn.get(id) ?? []} current={here} go={go} />;

  const folderMenu = (f: Folder) => (
    <MenuButton
      label={`Folder ${f.name}`}
      size={22}
      items={[
        { label: "Rename", onSelect: () => setDialog({ kind: "rename-folder", folder: f }) },
        ...(f.parent_id
          ? []
          : [
              {
                label: "New subfolder",
                icon: "plus" as const,
                onSelect: () => setDialog({ kind: "new-folder", parent: f }),
              },
            ]),
        "sep",
        {
          label: "Delete folder",
          icon: "trash",
          danger: true,
          hint: "keeps sessions",
          onSelect: () =>
            void api
              .deleteFolder(f.id)
              .then(
                () => route.name === "sessions" && route.view.kind === "folder" && route.view.id === f.id && go("/"),
              )
              .catch((e: Error) => onError(e.message)),
        },
      ]}
    />
  );

  return (
    <>
      <div className="brand">
        <BrineCube size={26} />
        <span className="wm">
          saltbe <span>brine</span>
        </span>
        <span
          className="ml-auto inline-flex items-center gap-1.5 font-mono text-[10.5px] text-[var(--t3)]"
          title={connected ? "Connected to Brine" : "Reconnecting…"}
          role="status"
        >
          {connected ? <i className="live-dot" /> : <i className="size-1.5 rounded-full bg-[var(--wait)]" />}
          {connected ? "live" : "offline"}
        </span>
      </div>
      <label className="search">
        <Icon name="search" size={15} />
        <input
          type="search"
          value={q}
          onChange={(e) => {
            setQuery(e.target.value);
            if (route.name !== "sessions") go("/");
          }}
          id="brine-search"
          placeholder="Search sessions"
          aria-label="Search sessions"
        />
        <span className="kbd hidden lg:inline-flex" aria-hidden="true">
          {MOD}K
        </span>
      </label>
      <Nav
        icon="spark"
        label="Live sessions"
        current={same(route, { kind: "live" })}
        onClick={() => go("/live")}
        right={<span className="meta c-green">{live} live</span>}
      />
      {noTasks ? null : (
        <Nav
          icon="check"
          label="Tasks"
          current={route.name === "tasks" || route.name === "task"}
          onClick={() => go("/tasks")}
          right={
            taskBadge > 0 ? (
              <span className="count c-wait" title={`${taskBadge} waiting on you`}>
                {taskBadge}
              </span>
            ) : null
          }
        />
      )}
      <VicentNav current={route.name === "vicent"} go={go} />
      <ChipNav current={route.name === "chip"} go={go} />
      <GunterNav current={route.name === "gunter"} go={go} />
      {/* No count: memory is not an inbox. Off: nothing about it shows. */}
      {memoryOn && !chipOn ? (
        <Nav icon="memory" label="Memory" current={route.name === "memory"} onClick={() => go("/memory")} />
      ) : null}
      {readOnly ? null : (
        <Nav
          icon="chat"
          label="Ask Brine"
          current={route.name === "brine" || docked}
          onClick={() => {
            if (route.name !== "brine") dock.toggle();
            onNavigate?.();
          }}
        />
      )}
      <Nav
        icon="broom"
        label="Clean up"
        current={false} // its page is a Settings tab: Settings is the one marked
        onClick={() => go("/settings/storage")}
        right={reclaim > 0 ? <span className="meta">{formatBytes(reclaim)}</span> : null}
      />

      <div className="sect">
        <span className="label">Folders</span>
        <button
          type="button"
          className="icon-btn"
          style={{ width: 22, height: 22 }}
          aria-label="New folder"
          title="New folder"
          onClick={() => setDialog({ kind: "new-folder" })}
        >
          <Icon name="plus" size={14} />
        </button>
      </div>
      <Nav
        icon="layers"
        label="All sessions"
        current={same(route, { kind: "all" })}
        onClick={() => go("/")}
        right={<span className="count">{list.length}</span>}
      />
      {folders.length ? null : rowsOf("")}
      {top.map((f) => {
        const kids = folders.filter((c) => c.parent_id === f.id);
        return (
          <div key={f.id}>
            <div className="group flex items-center">
              <Nav
                icon="folder"
                label={f.name}
                current={same(route, { kind: "folder", id: f.id })}
                onClick={() => go(viewPath({ kind: "folder", id: f.id }))}
                right={<span className="count">{count(f.id)}</span>}
              />
              <span className="-ml-1 opacity-60 group-hover:opacity-100">{folderMenu(f)}</span>
            </div>
            {rowsOf(f.id)}
            {kids.length ? (
              <div className="tree">
                {kids.map((c) => (
                  <div key={c.id}>
                    <div className="group flex items-center">
                      <Nav
                        label={c.name}
                        current={same(route, { kind: "folder", id: c.id })}
                        onClick={() => go(viewPath({ kind: "folder", id: c.id }))}
                        right={<span className="count">{count(c.id)}</span>}
                      />
                      <span className="-ml-1 opacity-60 group-hover:opacity-100">{folderMenu(c)}</span>
                    </div>
                    {rowsOf(c.id)}
                  </div>
                ))}
              </div>
            ) : null}
          </div>
        );
      })}
      {folders.length ? (
        <Nav
          icon="folder"
          label="Unfiled"
          current={same(route, { kind: "unfiled" })}
          onClick={() => go("/unfiled")}
          right={<span className="count">{count("")}</span>}
        />
      ) : null}
      {folders.length ? rowsOf("") : null}

      <div className="sect">
        <span className="label">Projects</span>
        <button
          type="button"
          className="icon-btn"
          style={{ width: 22, height: 22 }}
          aria-label="Add project"
          title="Add project"
          onClick={() => setDialog({ kind: "add-project" })}
        >
          <Icon name="plus" size={14} />
        </button>
      </div>
      {shown.map((p) => (
        <div key={p.id} className="group flex items-center">
          <Nav
            lead={<i className="swatch mr-0.5 ml-0.5" />}
            label={p.name}
            current={same(route, { kind: "project", name: p.name })}
            onClick={() => go(viewPath({ kind: "project", name: p.name }))}
            right={<span className="meta">{list.filter((s) => s.project_id === p.id).length}</span>}
          />
          {p.name === AGENT_PROJECT ? null : (
            <button
              type="button"
              className={cn(
                "icon-btn -ml-1 shrink-0",
                route.name === "files" && route.project === p.name
                  ? "text-[var(--t1)]"
                  : "opacity-60 group-hover:opacity-100",
              )}
              style={{ width: 22, height: 22 }}
              aria-label={`Files of ${p.name}`}
              title="Files"
              onClick={() => go(filesPath(p.name))}
            >
              <Icon name="file" size={13} />
            </button>
          )}
          <span className="-ml-1 opacity-60 group-hover:opacity-100">
            <MenuButton
              label={`Project ${p.name}`}
              size={22}
              header={<p className="sub trunc px-2.5 pt-1 pb-1.5 font-mono text-[11px]">{p.host_path}</p>}
              items={[
                ...(p.name === AGENT_PROJECT
                  ? []
                  : [{ label: "Files", icon: "file" as const, onSelect: () => go(filesPath(p.name)) }]),
                {
                  label: "New session",
                  icon: "plus",
                  onSelect: () => setDialog({ kind: "new-session", project: p.name }),
                },
                ...(readOnly || noTasks || p.name === AGENT_PROJECT
                  ? []
                  : [
                      {
                        label: "New task…",
                        icon: "check" as const,
                        onSelect: () => setDialog({ kind: "new-task", project: p.name }),
                      },
                    ]),
                {
                  label: "Move to folder…",
                  icon: "folder",
                  onSelect: () => setDialog({ kind: "move-project", project: p }),
                },
                "sep",
                {
                  label: "Project settings…",
                  icon: "gear",
                  onSelect: () => setDialog({ kind: "project-settings", project: p }),
                },
              ]}
            />
          </span>
        </div>
      ))}

      <div className="min-h-4 flex-1" />
      <Nav
        icon="trash"
        label="Trash"
        current={route.name === "trash"}
        onClick={() => go("/trash")}
        right={trash ? <span className="meta">{trash}</span> : null}
      />
      <hr className="mx-1 my-1.5 border-[var(--line)]" />
      <Nav
        icon="gear"
        label="Settings"
        current={route.name === "settings"}
        onClick={() => go(update?.available ? "/settings/updates" : "/settings")}
        right={update?.available ? <span className="upd-pill">Update</span> : null}
      />

      {dialog?.kind === "new-folder" ? (
        <FolderNameSheet
          title={dialog.parent ? `New folder in ${dialog.parent.name}` : "New folder"}
          action="Create folder"
          onSubmit={(name) =>
            api.addFolder(name, dialog.parent?.id).then((f) => go(viewPath({ kind: "folder", id: f.id })))
          }
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "rename-folder" ? (
        <FolderNameSheet
          title="Rename folder"
          initial={dialog.folder.name}
          action="Rename"
          onSubmit={(name) => api.renameFolder(dialog.folder, name)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "project-settings" ? (
        <ProjectSettingsSheet project={dialog.project} onClose={() => setDialog(null)} onError={onError} />
      ) : dialog?.kind === "move-project" ? (
        <MoveSheet
          what={dialog.project.name}
          current={dialog.project.folder_id ?? ""}
          folders={folders}
          onMove={(f) => api.moveProject(dialog.project.id, f)}
          onClose={() => setDialog(null)}
        />
      ) : dialog?.kind === "add-project" ? (
        <AddProjectSheet onClose={() => setDialog(null)} onError={onError} />
      ) : dialog?.kind === "new-task" ? (
        <NewTaskSheet
          projects={projects}
          initialProject={dialog.project}
          onClose={() => {
            setDialog(null);
            onNavigate?.();
          }}
          onError={onError}
        />
      ) : dialog?.kind === "new-session" ? (
        <NewSessionSheet
          projects={projects}
          initialProject={dialog.project}
          onClose={() => setDialog(null)}
          onError={onError}
        />
      ) : null}
    </>
  );
}

/** Desktop: floating sidebar + page. Phone: a top bar whose menu opens the sidebar as a drawer. */
export function AppShell({
  route,
  title,
  actions,
  children,
  onError,
  bare,
  height,
}: {
  route: Route;
  title: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  onError: (m: string) => void;
  /** The page fills the whole area: no top bar on a computer (a phone keeps it, for the menu). */
  bare?: boolean;
  /** A height in pixels instead of the screen's (above a phone's keyboard). */
  height?: number | null;
}) {
  const [drawer, setDrawer] = useState(false);
  useShortcuts();
  useEffect(() => {
    if (!drawer) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setDrawer(false);
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [drawer]);

  return (
    <div className="tank flex h-dvh gap-2.5 lg:p-2.5" style={height ? { height } : undefined}>
      <aside className="side hidden w-[264px] shrink-0 lg:flex" aria-label="Sidebar">
        <Sidebar route={route} onError={onError} />
      </aside>
      <div className="flex min-w-0 flex-1 flex-col">
        <header
          className={cn(
            "pt-safe flex min-h-[52px] shrink-0 items-center gap-2 px-3 lg:px-1.5 lg:pl-2.5",
            bare && "lg:hidden",
          )}
        >
          <button
            type="button"
            className="icon-btn -ml-1 lg:hidden"
            aria-label="Open menu"
            onClick={() => setDrawer(true)}
          >
            <Icon name="menu" size={18} />
          </button>
          <div className="min-w-0 flex-1">{title}</div>
          {actions}
          <AskBrineButton />
        </header>
        {bare ? (
          <main className="relative flex min-h-0 flex-1 flex-col">{children}</main>
        ) : (
          <main className="scroll px-3 pb-24 lg:px-1.5 lg:pb-6 lg:pl-2.5">{children}</main>
        )}
      </div>
      {drawer ? (
        <div className="fixed inset-0 z-40 lg:hidden" role="presentation">
          <button type="button" className="scrim" aria-label="Close menu" onClick={() => setDrawer(false)} />
          <aside className="side drawer-in pt-safe absolute inset-y-2 left-2 w-[min(300px,85vw)]" aria-label="Sidebar">
            <Sidebar route={route} onNavigate={() => setDrawer(false)} onError={onError} />
          </aside>
        </div>
      ) : null}
    </div>
  );
}

/** Opens Ask Brine on the right; there on every page. */
const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
/** The shortcut modifier as the keyboard shows it. */
export const MOD = isMac ? "⌘" : "Ctrl ";

const MODE_LABEL: Record<Autonomy, string> = { ask: "Ask me", assist: "Assist", autopilot: "Autopilot" };

/** Typing somewhere that owns its keys: a field, or a terminal (Ctrl+K and Ctrl+J are shell keys). */
function typingIn(t: EventTarget | null): boolean {
  const el = t instanceof HTMLElement ? t : null;
  if (!el) return false;
  return !!el.closest("input, textarea, select, [contenteditable=''], [contenteditable='true'], .xterm");
}

/** ⌘J Ask Brine, ⌘K search, N new session (Ctrl on Windows and Linux). */
function useShortcuts() {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.repeat) return;
      const mod = isMac ? e.metaKey : e.ctrlKey;
      const key = e.key.toLowerCase();
      if (mod && !e.altKey && !e.shiftKey && (key === "j" || key === "k")) {
        if (e.target instanceof HTMLElement && e.target.closest(".xterm")) return;
        e.preventDefault();
        if (key === "j") dock.toggle();
        else {
          const search = document.getElementById("brine-search");
          if (search && search.offsetParent) search.focus();
          else navigate("/");
        }
        return;
      }
      if (key === "n" && !mod && !e.altKey && !e.metaKey && !e.ctrlKey && !typingIn(e.target)) {
        if (document.querySelector("[role=dialog]")) return;
        e.preventDefault();
        window.dispatchEvent(new Event(NEW_SESSION_EVENT));
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
}

/** Fired by the N shortcut; the page that can start a session listens. */
export const NEW_SESSION_EVENT = "brine:new-session";

export function AskBrineButton({ compact }: { compact?: boolean }) {
  const { open } = useDock();
  const readOnly = useReadOnly();
  const { info } = useAgentInfo();
  if (open && !readOnly) return null;
  const mode = info ? MODE_LABEL[info.mode] : null;
  return (
    <button
      type="button"
      className={cn("btn ask-btn", compact && "compact")}
      onClick={() => dock.open()}
      title={`Ask Brine: it drives your sessions${mode ? ` · autonomy: ${mode}` : ""} (${MOD}J)`}
      aria-label="Ask Brine"
    >
      <BrineCube size={15} />
      <span className={compact ? "sr-only" : "hidden sm:inline"}>Ask Brine</span>
      {mode && !compact ? <span className="t3 hidden font-normal md:inline">{mode}</span> : null}
      {compact ? null : (
        <span className="kbd hidden lg:inline-flex" aria-hidden="true">
          {MOD}J
        </span>
      )}
    </button>
  );
}

export function PageTitle({ children, sub }: { children: ReactNode; sub?: ReactNode }) {
  return (
    <div className="min-w-0">
      <h1 className="h1 trunc text-[17px] lg:text-[20px]">{children}</h1>
      {sub ? <p className="sub trunc lg:hidden">{sub}</p> : null}
    </div>
  );
}
