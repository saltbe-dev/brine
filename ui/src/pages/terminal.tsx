import { cn } from "../brand";
import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { WebglAddon } from "@xterm/addon-webgl";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { Terminal } from "@xterm/xterm";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { api, wsURL } from "../lib/api";
import { backoff } from "../lib/backoff";
import { copyOr, copyText, frames, osc52, readClipboard } from "../lib/clipboard";
import { addSessionFile, filesIn, pickFiles } from "../lib/files";
import { useFeed, useFeedEvent } from "../lib/feed";
import { mainNews, type Sent } from "../lib/workfiles";
import { withCtrl } from "../lib/keys";
import { useReadOnly } from "../lib/me";
import { setMuted } from "../lib/notify";
import { setPrefs, usePrefs } from "../lib/prefs";
import { savedWith, termKey, zoomed, type PaletteEntry, type TermKey } from "../lib/term-tools";
import { FindBar, OutputSearch, TermPalette } from "../components/term-tools";
import { navigate } from "../lib/router";
import {
  AGENT_PROJECT,
  attentionFirst,
  CLI_LABEL,
  formatMem,
  chipOf,
  phaseOf,
  sortSessions,
  userSessions,
  type Session,
  type SessionMap,
  plural,
} from "../lib/sessions";
import { AskBar } from "../components/ask-bar";
import { Watermark } from "../lib/watermark";
import { BrineCube, CliCube } from "../components/cli-cube";
import { Icon, type IconName } from "../components/icons";
import { KeyBar } from "../components/key-bar";
import { PullRequestSheet } from "../components/pull-request";
import { Sheet } from "../components/sheet";
import { terminalTheme } from "../components/term-theme";
import { Meter, StatusChip } from "../components/status";
import { MenuButton, type MenuItem } from "../components/menu";
import { AskBrineButton } from "../components/shell";
import { dock, useDock } from "../lib/brine-dock";
import { isShellId, MAIN_TAB, PREVIEW_TAB, resolveTab, shellLabel, tabAfterClose } from "../lib/shells";
import { PreviewBoundary, PreviewPane } from "../components/preview";

/** The terminal palette follows the theme's terminal background. */
type Conn = "connecting" | "live" | "reconnecting" | "ended";
interface TermState {
  cols: number;
  rows: number;
  conn: Conn;
}

/** Tracks the visual viewport so the terminal sits above the phone keyboard (iOS ignores interactive-widget). */
function useViewportHeight(): number | null {
  const [h, setH] = useState<number | null>(null);
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const on = () => {
      setH(vv.height);
      window.scrollTo(0, 0);
    };
    on();
    vv.addEventListener("resize", on);
    return () => vv.removeEventListener("resize", on);
  }, []);
  return h;
}

const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);
const touch = typeof matchMedia !== "undefined" && matchMedia("(pointer: coarse)").matches;

/** Sessions in rail order: running first, then the rest; newest first inside each. */
type Step = 1 | -1 | "waiting";

/** Commits on a running session's branch, refreshed when it finishes a turn. */
function useAhead(s: Session | undefined): number {
  const [n, setN] = useState(0);
  const key = s?.status === "running" ? `${s.id}|${s.attention_at ?? ""}` : "";
  useEffect(() => {
    if (!key) {
      setN(0);
      return;
    }
    let live = true;
    api
      .changes(key.split("|")[0]!)
      .then((c) => live && setN(c.commits))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [key]);
  return n;
}

function railOrder(sessions: SessionMap): Session[] {
  const all = attentionFirst(sortSessions(userSessions(sessions)));
  return [...all.filter((s) => s.status === "running"), ...all.filter((s) => s.status !== "running")];
}

export function TerminalPage({ name, onError }: { name: string; onError: (m: string) => void }) {
  const { sessions, loaded } = useFeed();
  const session = [...sessions.values()].find((s) => s.name === name);
  const height = useViewportHeight();
  const [sheet, setSheet] = useState(false);
  const [term, setTerm] = useState<TermState>({ cols: 0, rows: 0, conn: "connecting" });
  const order = railOrder(sessions);
  const others = order.filter((s) => s.name !== name);
  const waitingOther = others.find((s) => phaseOf(s) === "waiting");

  useEffect(() => {
    if (loaded && !session) navigate("/", true);
  }, [loaded, session]);

  const step = useCallback(
    (dir: Step) => {
      const list = railOrder(sessions);
      const i = list.findIndex((s) => s.name === name);
      const next =
        dir === "waiting"
          ? [...list.slice(i + 1), ...list.slice(0, Math.max(i, 0))].find((s) => phaseOf(s) === "waiting")
          : list[(i + dir + list.length) % list.length];
      if (next && next.name !== name) navigate(`/s/${encodeURIComponent(next.name)}`, true);
    },
    [sessions, name],
  );

  const ahead = useAhead(session);
  const shellTabs = useShells(session, onError);
  // `exit` in a shell ends its tmux session: drop the tab instead of leaving a dead one.
  const { active: activeTab, forget } = shellTabs;
  useEffect(() => {
    if (term.conn === "ended" && isShellId(activeTab)) forget(activeTab);
  }, [term.conn, activeTab, forget]);
  const act = (a: "pause" | "stop") => {
    if (session) api.action(session.id, a).catch((e: Error) => onError(e.message));
  };
  const [publishing, setPublishing] = useState(false);
  const publish = () => {
    if (!session || publishing) return;
    setPublishing(true);
    api
      .publish(session.id)
      .then((r) => onError(r.result.split("\n")[0] ?? "Published."))
      .catch((e: Error) => onError(e.message))
      .finally(() => setPublishing(false));
  };
  const [prOpen, setPROpen] = useState(false);
  const agentSession = session?.project === AGENT_PROJECT;
  const readOnly = useReadOnly();
  const prefs = usePrefs();
  const mutedHere = session ? prefs.mutes.includes(session.id) : false;
  const menu: (MenuItem | "sep")[] = [];
  if (session) {
    menu.push({
      label: mutedHere ? "Unmute on this device" : "Mute on this device",
      icon: mutedHere ? "bell" : "bell-off",
      onSelect: () => void setMuted(prefs, session.id, !mutedHere).catch((e: Error) => onError(e.message)),
    });
    if (!agentSession && !readOnly)
      menu.push(
        "sep",
        {
          label: session.taken_over ? "Hand back to the agent" : "Take over",
          icon: "hand",
          hint: session.taken_over ? "agents may type again" : "agents can only read",
          onSelect: () => void api.takeOver(session.id, !session.taken_over).catch((e: Error) => onError(e.message)),
        },
        {
          label: publishing ? "Publishing…" : "Publish branch",
          icon: "upload",
          hint: ahead ? `push ${plural(ahead, "commit")} to GitHub` : "push to GitHub",
          onSelect: publish,
        },
        {
          label: "Push and open a pull request…",
          icon: "upload",
          onSelect: () => setPROpen(true),
        },
        {
          label: "Copy branch name",
          icon: "copy",
          onSelect: () => copyOr(session.branch, onError),
        },
      );
  }

  return (
    <div className="tank flex gap-2.5 lg:p-2.5" style={{ height: height ? `${height}px` : "100dvh" }}>
      <Rail />
      <section className="flex min-w-0 flex-1 flex-col overflow-hidden lg:rounded-[var(--r-xl)] lg:border lg:border-[var(--line)] lg:bg-[var(--panel)]">
        <header className="pt-safe flex min-h-[52px] shrink-0 items-center gap-2 border-b border-[var(--line)] px-2 lg:px-3">
          <button
            type="button"
            onClick={() => navigate("/")}
            className="icon-btn"
            aria-label="Back to sessions"
            style={{ width: 36, height: 36 }}
          >
            <Icon name="chev-l" size={18} />
          </button>
          {session ? <CliCube cli={session.cli} status={session.status} size={24} /> : null}
          <div className="min-w-0 flex-1 leading-tight">
            <div className="flex items-center gap-2">
              <h1 className="trunc text-[15px] font-semibold text-[var(--t1)]">{name}</h1>
              {session ? <StatusChip session={session} sm /> : null}
              {readOnly ? (
                <span className="tag view" title="This device can watch, not type">
                  view only
                </span>
              ) : null}
              {session?.taken_over ? (
                <span className="tag" title="Orchestrators can only read this session until you hand it back">
                  yours
                </span>
              ) : null}
            </div>
            <p className="trunc font-mono text-[10.5px] text-[var(--t3)]">
              {session ? `${CLI_LABEL[session.cli]} · ${session.project} · ${session.branch}` : "…"}
              {ahead ? (
                <span
                  className="ml-1.5 text-[var(--t2)]"
                  title={`${ahead} commits on this branch, not on where it started`}
                >
                  ↑{ahead}
                </span>
              ) : null}
            </p>
          </div>
          {session?.status === "running" && session.stats ? (
            <div className="meters mr-2 hidden md:flex">
              <Meter
                name="cpu"
                value={session.stats.CPUPercent / 2}
                label={`${session.stats.CPUPercent.toFixed(0)}%`}
              />
              <Meter
                name="mem"
                value={session.stats.MemLimit ? (100 * session.stats.MemBytes) / session.stats.MemLimit : 0}
                label={formatMem(session.stats.MemBytes)}
              />
            </div>
          ) : null}
          {session?.status === "running" && !readOnly && !agentSession ? (
            <>
              <button
                type="button"
                className="icon-btn hidden sm:inline-flex"
                aria-label="Pause"
                title="Pause (freezes the container)"
                onClick={() => act("pause")}
              >
                <Icon name="pause" size={15} />
              </button>
              <button
                type="button"
                className="icon-btn hidden sm:inline-flex"
                aria-label="Stop"
                title="Stop"
                onClick={() => act("stop")}
              >
                <Icon name="stop" size={14} />
              </button>
            </>
          ) : null}
          <span className="lg:hidden">
            <AskBrineButton compact />
          </span>
          {session ? <MenuButton label="Session actions" items={menu} /> : null}
        </header>
        {session?.status === "running" && session.project !== AGENT_PROJECT ? (
          <MainNews key={session.id} session={session} onError={onError} />
        ) : null}
        {session?.status === "running" ? <ShellTabs session={session} tabs={shellTabs} /> : null}
        {session?.status === "running" && shellTabs.active === PREVIEW_TAB ? (
          // A failing preview never takes the terminal or this page with it.
          <PreviewBoundary key={session.id}>
            <PreviewPane session={session} onError={onError} />
          </PreviewBoundary>
        ) : session?.status === "running" ? (
          <TerminalView
            key={`${session.id}/${shellTabs.active}`}
            session={session}
            shell={shellTabs.active === MAIN_TAB ? undefined : shellTabs.active}
            onNewTab={shellTabs.shells.length < shellTabs.max && !shellTabs.busy ? shellTabs.open : undefined}
            onState={setTerm}
            onStep={step}
            onError={onError}
          />
        ) : session ? (
          <NotRunning session={session} onError={onError} />
        ) : (
          <div className="flex-1" />
        )}
        {session?.status === "running" ? (
          <footer className="hidden h-7 shrink-0 items-center gap-4 border-t border-[var(--line)] px-3 font-mono text-[10.5px] text-[var(--t4)] lg:flex">
            <span className="inline-flex items-center gap-1.5">
              {term.conn === "live" ? (
                <i className="live-dot" />
              ) : (
                <i className="size-1.5 rounded-full bg-[var(--wait)]" />
              )}
              {term.conn === "live" ? "connected" : term.conn}
            </span>
            {term.cols ? (
              <span>
                {term.cols} × {term.rows}
              </span>
            ) : null}
            <span className="flex-1" />
            <span>
              <span className="kbd">⌥↑</span> <span className="kbd">⌥↓</span> switch session
            </span>
            <span>
              <span className="kbd">⌥W</span> next waiting
            </span>
          </footer>
        ) : null}
        {others.length ? (
          <button
            type="button"
            onClick={() => setSheet(true)}
            className="flex h-10 shrink-0 items-center gap-2 border-t border-[var(--line)] bg-[var(--panel)] px-4 text-[12px] text-[var(--t2)] xl:hidden"
          >
            <Icon name="chev-d" size={14} className="rotate-180" />
            {waitingOther ? (
              <span className="c-wait trunc">
                {waitingOther.name} is waiting
                {others.filter((s) => phaseOf(s) === "waiting").length > 1
                  ? ` · +${others.filter((s) => phaseOf(s) === "waiting").length - 1}`
                  : ""}
              </span>
            ) : (
              <>{plural(others.length, "other session")}</>
            )}
            <span className="flex-1" />
            {others.slice(0, 4).map((s) => (
              <CliCube key={s.id} cli={s.cli} status={s.status} size={16} />
            ))}
          </button>
        ) : null}
      </section>
      {prOpen && session ? (
        <PullRequestSheet session={session} onClose={() => setPROpen(false)} onOpened={() => {}} />
      ) : null}
      <aside className="side hidden w-[280px] shrink-0 xl:flex" aria-label="Other sessions">
        <SessionList current={name} sessions={order} onError={onError} />
      </aside>
      {sheet ? (
        <Sheet title="Sessions" onClose={() => setSheet(false)}>
          <div className="-mx-2 max-h-[60vh] overflow-auto pb-2">
            <SessionList current={name} sessions={order} onPick={() => setSheet(false)} bare onError={onError} />
          </div>
        </Sheet>
      ) : null}
    </div>
  );
}

interface ShellTabsState {
  shells: string[];
  max: number;
  active: string;
  setActive: (id: string) => void;
  open: () => void;
  close: (id: string) => void;
  busy: boolean;
  /** Drops a tab whose shell already ended. */
  forget: (id: string) => void;
}

/** The session's extra shells (tmux sessions in its container) and which tab is showing. */
function useShells(session: Session | undefined, onError: (m: string) => void): ShellTabsState {
  const sid = session?.status === "running" ? session.id : "";
  const [shells, setShells] = useState<string[]>([]);
  const [max, setMax] = useState(6);
  const [active, setActive] = useState(MAIN_TAB);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setShells([]);
    // /s/<name>#preview opens on the preview (after changes from Vicent came in).
    if (sid && location.hash === "#preview") {
      history.replaceState(null, "", location.pathname + location.search);
      setActive(PREVIEW_TAB);
    } else setActive(MAIN_TAB);
    if (!sid) return;
    let live = true;
    api
      .shells(sid)
      .then((r) => {
        if (!live) return;
        setShells(r.shells);
        setMax(r.max);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [sid]);

  const open = () => {
    if (!sid || busy) return;
    setBusy(true);
    api
      .openShell(sid)
      .then(({ id }) => {
        setShells((l) => (l.includes(id) ? l : [...l, id].sort((a, b) => Number(a.slice(3)) - Number(b.slice(3)))));
        setActive(id);
      })
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  const close = (id: string) => {
    if (!sid || !isShellId(id)) return;
    api
      .closeShell(sid, id)
      .catch((e: Error) => onError(e.message))
      .finally(() => {
        setActive((a) => (a === id ? tabAfterClose(shells, id) : a));
        setShells((l) => l.filter((x) => x !== id));
      });
  };
  const forget = useCallback((id: string) => {
    setActive((a) => (a === id ? MAIN_TAB : a));
    setShells((l) => l.filter((x) => x !== id));
  }, []);
  return { shells, max, active: resolveTab(shells, active), setActive, open, close, busy, forget };
}

/**
 * Main changed through the project's Files screen after this session
 * started. Nothing in the session moves by itself: Bring in fetches main as
 * github/<branch>, for the agent (or you) to merge.
 */
function MainNews({ session, onError }: { session: Session; onError: (m: string) => void }) {
  const readOnly = useReadOnly();
  const [news, setNews] = useState<Sent | null>(null);
  const [brought, setBrought] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const id = session.id;
  const check = useCallback(() => {
    mainNews
      .get(id)
      .then((r) => setNews(r.news))
      .catch(() => {});
  }, [id]);
  useEffect(check, [check]);
  useFeedEvent("project.files", check);
  if (readOnly || (!news && !brought)) return null;
  return (
    <div
      className="mx-2 mb-1.5 flex flex-wrap items-center gap-2 rounded-[var(--r-md)] border border-[var(--line)] bg-[var(--surface)] px-3 py-2 text-[12.5px]"
      role="status"
    >
      <Icon name="branch" size={14} className="shrink-0 text-[var(--wait)]" />
      <span className="min-w-0 flex-1 text-[var(--t2)]">
        {brought
          ? `In the session as ${brought}. Ask the agent to merge it when it suits the work.`
          : `${news?.to ?? "main"} has news from Files: ${news?.title ?? ""}`}
      </span>
      {brought ? (
        <button type="button" className="icon-btn" aria-label="Close" onClick={() => setBrought(null)}>
          <Icon name="x" size={13} />
        </button>
      ) : (
        <>
          <button
            type="button"
            className="btn sm"
            disabled={busy}
            title="Fetch it into the session; nothing of the session changes"
            onClick={() => {
              setBusy(true);
              mainNews
                .bring(id)
                .then((r) => {
                  setBrought(r.ref);
                  setNews(null);
                })
                .catch((e: Error) => onError(e.message))
                .finally(() => setBusy(false));
            }}
          >
            {busy ? "Bringing in…" : "Bring into session"}
          </button>
          <button
            type="button"
            className="btn sm ghost"
            onClick={() => {
              setNews(null);
              mainNews.dismiss(id).catch(() => {});
            }}
          >
            Not now
          </button>
        </>
      )}
    </div>
  );
}

/** Tabs above the terminal: the CLI first, then the shells opened next to it. */
function ShellTabs({ session, tabs }: { session: Session; tabs: ShellTabsState }) {
  const readOnly = useReadOnly();
  const tab = (id: string, label: string, icon: ReactNode, closable: boolean) => (
    <div
      key={id}
      role="tab"
      tabIndex={0}
      aria-selected={tabs.active === id}
      className="tab"
      onClick={() => tabs.setActive(id)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          tabs.setActive(id);
        }
      }}
    >
      {icon}
      {label}
      {closable && !readOnly ? (
        <button
          type="button"
          className="x"
          aria-label={`Close ${label}`}
          title="Close"
          onClick={(e) => {
            e.stopPropagation();
            tabs.close(id);
          }}
        >
          <Icon name="x" size={12} />
        </button>
      ) : null}
    </div>
  );
  return (
    <div className="tabs shrink-0" role="tablist" aria-label="Terminals">
      {tab(MAIN_TAB, session.cli, <CliCube cli={session.cli} status={session.status} size={14} />, false)}
      {tabs.shells.map((id) => tab(id, shellLabel(id), <Icon name="term" size={14} />, true))}
      {tab(PREVIEW_TAB, "Preview", <Icon name="monitor" size={14} />, false)}
      {!readOnly ? (
        <button
          type="button"
          className="icon-btn"
          style={{ width: 26, height: 26, margin: "0 0 3px 2px" }}
          aria-label="New terminal"
          title={tabs.shells.length >= tabs.max ? `At most ${tabs.max} shells` : "New terminal"}
          disabled={tabs.busy || tabs.shells.length >= tabs.max}
          onClick={tabs.open}
        >
          <Icon name="plus" size={15} />
        </button>
      ) : null}
    </div>
  );
}

/** The collapsed sidebar next to a terminal. */
function Rail() {
  const { sessions } = useFeed();
  const docked = useDock().open;
  const live = userSessions(sessions).filter((s) => s.status === "running").length;
  const b = (icon: IconName, label: string, path: string, badge?: number) => (
    <button type="button" className="rail-btn" title={label} aria-label={label} onClick={() => navigate(path)}>
      <Icon name={icon} size={18} />
      {badge ? <span className="badge">{badge}</span> : null}
    </button>
  );
  return (
    <aside className="side hidden w-14 shrink-0 items-center gap-1 px-2 lg:flex" aria-label="Sidebar (collapsed)">
      <button
        type="button"
        className="mb-2 flex h-9 items-center"
        aria-label="All sessions"
        onClick={() => navigate("/")}
      >
        <BrineCube size={26} />
      </button>
      {b("layers", "All sessions", "/")}
      {b("spark", `Live sessions · ${live}`, "/live", live)}
      {b("broom", "Clean up", "/settings/storage")}
      <button
        type="button"
        className="rail-btn"
        title="Ask Brine"
        aria-label="Ask Brine"
        aria-current={docked ? "page" : undefined}
        onClick={dock.toggle}
      >
        <Icon name="chat" size={18} />
      </button>
      <div className="flex-1" />
      {b("trash", "Trash", "/trash")}
      {b("gear", "Settings", "/settings")}
    </aside>
  );
}

function SessionList({
  current,
  sessions,
  onPick,
  bare,
  onError,
}: {
  current: string;
  sessions: Session[];
  onPick?: () => void;
  bare?: boolean;
  onError: (m: string) => void;
}) {
  const live = sessions.filter((s) => s.status === "running");
  const idle = sessions.filter((s) => s.status !== "running");
  const row = (s: Session) => (
    <li key={s.id}>
      <button
        type="button"
        aria-current={s.name === current ? "page" : undefined}
        onClick={() => {
          onPick?.();
          if (s.name !== current) navigate(`/s/${encodeURIComponent(s.name)}`, true);
        }}
        className={cn(
          "flex w-full items-center gap-2.5 rounded-[var(--r-md)] px-2.5 py-2 text-left transition-colors hover:bg-[rgb(var(--ink)/0.05)]",
          s.name === current && "bg-[rgb(var(--ink)/0.08)] shadow-[var(--edge)]",
        )}
      >
        <CliCube cli={s.cli} status={s.status} size={22} />
        <span className="min-w-0 flex-1 leading-tight">
          <span className="trunc block text-[13px] font-medium text-[var(--t1)]">
            {s.name}
            {s.name === current ? (
              <span className="ml-1.5 text-[11px] font-normal text-[var(--t4)]">· here</span>
            ) : null}
          </span>
          <span className="trunc block text-[11px] text-[var(--t3)]">
            {CLI_LABEL[s.cli]} · {s.project}
          </span>
        </span>
        <StatusChip session={s} sm />
      </button>
      {phaseOf(s) === "waiting" ? <AskBar session={s} onError={onError} className="mx-2 mt-1 mb-1.5" /> : null}
    </li>
  );
  return (
    <div className={cn("flex min-h-0 flex-1 flex-col", !bare && "-mx-1")}>
      {!bare ? (
        <div className="flex h-8 items-center gap-2 px-2.5">
          <span className="label">Sessions</span>
          <span className="mono text-[11px] text-[var(--green)]">{live.length} live</span>
        </div>
      ) : null}
      {live.length ? (
        <>
          <p className="label px-2.5 pt-2 pb-1">Live</p>
          <ul className="space-y-0.5">{live.map(row)}</ul>
        </>
      ) : null}
      {idle.length ? (
        <>
          <p className="label px-2.5 pt-3 pb-1">Idle</p>
          <ul className="space-y-0.5">{idle.map(row)}</ul>
        </>
      ) : null}
    </div>
  );
}

function NotRunning({ session, onError }: { session: Session; onError: (m: string) => void }) {
  const action = session.status === "paused" ? "resume" : session.status === "creating" ? null : "start";
  const readOnly = useReadOnly();
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-4 bg-[var(--term-bg)] p-6 text-center">
      <CliCube cli={session.cli} status={session.status} size={64} />
      <p className="text-[13px] text-[var(--t2)]">
        {session.status === "creating"
          ? "Starting…"
          : session.status === "paused"
            ? "This session is paused: its processes are frozen."
            : `This session is ${chipOf(session).label.toLowerCase()}.`}
      </p>
      {session.error ? <p className="sub c-red max-w-md font-mono">{session.error}</p> : null}
      {action && !readOnly ? (
        <button
          type="button"
          className="btn primary"
          onClick={() => void api.action(session.id, action).catch((e: Error) => onError(e.message))}
        >
          <Icon name="play" size={14} /> {action === "resume" ? "Resume" : "Start"}
        </button>
      ) : null}
    </div>
  );
}

function TerminalView({
  session,
  shell,
  onState,
  onStep,
  onError,
  onNewTab,
}: {
  session: Session;
  /** An extra shell's id; the CLI's own terminal when absent. */
  shell?: string;
  onState: (s: TermState) => void;
  onStep: (dir: Step) => void;
  onError: (m: string) => void;
  /** Opens another terminal tab (the command palette offers it). */
  onNewTab?: () => void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const { termFontSize, termCommands } = usePrefs();
  const fontOf = (n: number) => (window.innerWidth < 500 ? Math.min(n, 12) : n);
  // Read when the terminal is made; later sizes are applied to it live.
  const fontRef = useRef(termFontSize);
  fontRef.current = termFontSize;
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const searchRef = useRef<SearchAddon | null>(null);
  const [finding, setFinding] = useState(false);
  const [results, setResults] = useState<{ index: number; count: number } | null>(null);
  const [palette, setPalette] = useState(false);
  // Searching everything printed: the text typed so far.
  const [all, setAll] = useState<string | null>(null);
  const tool = (k: TermKey) => {
    if (k === "find") setFinding(true);
    else if (k === "palette") setPalette(true);
    else setPrefs({ termFontSize: zoomed(fontRef.current, k) });
  };
  const toolRef = useRef(tool);
  const readOnly = useReadOnly();
  const [conn, setConn] = useState<Conn>("connecting");
  const [ctrl, setCtrl] = useState(false);
  const ctrlRef = useRef(false);
  const stepRef = useRef(onStep);
  const stateRef = useRef(onState);
  useEffect(() => {
    stepRef.current = onStep;
    stateRef.current = onState;
    toolRef.current = tool;
  });
  const io = useRef<{ send: (d: string) => void; paste: (d: string) => void; focus: () => void }>({
    send: () => {},
    paste: () => {},
    focus: () => {},
  });
  const [copied, setCopied] = useState(false);
  const [sending, setSending] = useState(0);
  const [over, setOver] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const t = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(t);
  }, [copied]);

  // A file goes to the session's container, and its path is typed for the CLI:
  // Claude Code turns an image's path into the image.
  const attach = async (files: File[]) => {
    if (readOnly || !files.length) return;
    setSending((n) => n + files.length);
    for (const f of files) {
      try {
        io.current.paste((await addSessionFile(session.id, f)) + " ");
      } catch (e) {
        onError((e as Error).message);
      } finally {
        setSending((n) => n - 1);
      }
    }
  };
  const attachRef = useRef(attach);
  useEffect(() => {
    attachRef.current = attach;
  });

  useEffect(() => {
    const el = host.current;
    if (!el) return;
    const term = new Terminal({
      allowProposedApi: true,
      fontFamily: '"JetBrains Mono Variable", ui-monospace, Menlo, monospace',
      fontSize: fontOf(fontRef.current),
      lineHeight: 1.15,
      scrollback: 10_000,
      macOptionIsMeta: true,
      theme: terminalTheme(),
      // A view-only device watches; Brine drops its input anyway.
      disableStdin: readOnly,
      cursorBlink: !readOnly,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new Unicode11Addon());
    term.loadAddon(new WebLinksAddon());
    const search = new SearchAddon();
    term.loadAddon(search);
    const found = search.onDidChangeResults((r) => setResults({ index: r.resultIndex, count: r.resultCount }));
    term.unicode.activeVersion = "11";
    term.open(el);
    // The GPU draws the terminal: much faster with a lot of output. Without
    // WebGL (or when the browser takes it back) the default renderer stays.
    try {
      const gl = new WebglAddon();
      gl.onContextLoss(() => gl.dispose());
      term.loadAddon(gl);
    } catch {
      /* no WebGL */
    }
    termRef.current = term;
    fitRef.current = fit;
    searchRef.current = search;
    // Alt+Up / Alt+Down switch sessions instead of reaching the CLI.
    term.attachCustomKeyEventHandler((e) => {
      // The terminal's own tools: find, text size, the command palette.
      const k = termKey(e, mac);
      if (k) {
        if (e.type === "keydown") {
          e.preventDefault();
          toolRef.current(k);
        }
        return false;
      }
      if (
        e.type === "keydown" &&
        e.altKey &&
        !e.ctrlKey &&
        !e.metaKey &&
        (e.key === "ArrowUp" || e.key === "ArrowDown")
      ) {
        stepRef.current(e.key === "ArrowUp" ? -1 : 1);
        return false;
      }
      // Alt+W: the next session waiting for you.
      if (e.type === "keydown" && e.altKey && !e.ctrlKey && !e.metaKey && e.code === "KeyW") {
        stepRef.current("waiting");
        return false;
      }
      // Ctrl+V pastes and Ctrl+C copies a selection, as everywhere else: left
      // to the browser, which then fires the paste and copy events. (xterm.js
      // would send the control characters.) On a Mac those are Cmd+V and Cmd+C.
      if (!mac && e.ctrlKey && !e.altKey && !e.metaKey) {
        if (e.code === "KeyV") return false;
        if (e.code === "KeyC" && term.hasSelection()) {
          if (e.type === "keydown") setTimeout(() => term.clearSelection(), 50);
          return false;
        }
      }
      return true;
    });
    // tmux owns the mouse, so it is tmux that hands over what was selected.
    // Only right after the person did something here: a program must not
    // replace the clipboard behind their back.
    let touched = 0;
    const onTouch = () => (touched = Date.now());
    const osc = term.parser.registerOscHandler(52, (data) => {
      const text = osc52(data);
      if (text && Date.now() - touched < 3000) void copyText(text).then((ok) => ok && setCopied(true));
      return true;
    });
    // Before xterm.js sees them: a pasted or dropped file.
    const onPaste = (e: ClipboardEvent) => {
      const files = filesIn(e.clipboardData);
      if (!files.length) return;
      e.preventDefault();
      e.stopPropagation();
      void attachRef.current(files);
    };
    const onDrag = (e: DragEvent) => {
      if (readOnly || !e.dataTransfer?.types.includes("Files")) return;
      e.preventDefault();
      setOver(e.type === "dragover");
      if (e.type === "drop") void attachRef.current(filesIn(e.dataTransfer, true));
    };
    el.addEventListener("paste", onPaste, true);
    for (const t of ["dragover", "dragleave", "drop"] as const) el.addEventListener(t, onDrag);
    for (const t of ["pointerdown", "pointerup", "keydown"] as const) el.addEventListener(t, onTouch, true);
    const refit = () => {
      try {
        fit.fit();
      } catch {
        /* hidden */
      }
    };
    refit();

    let state: TermState = { cols: term.cols, rows: term.rows, conn: "connecting" };
    const report = (patch: Partial<TermState>) => {
      state = { ...state, ...patch };
      if (patch.conn) setConn(patch.conn);
      stateRef.current(state);
    };
    report({});

    const enc = new TextEncoder();
    let ws: WebSocket | null = null;
    let attempt = 0;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let resizeTimer: ReturnType<typeof setTimeout> | undefined;
    let disposed = false;
    let ended = false;

    const sendCtl = (o: object) => {
      if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify(o));
    };
    const sendData = (d: string | Uint8Array) => {
      if (ws?.readyState !== WebSocket.OPEN) return;
      for (const f of frames(typeof d === "string" ? enc.encode(d) : d)) ws.send(f as Uint8Array<ArrayBuffer>);
    };
    const wm = new Watermark(
      () => sendCtl({ t: "pause" }),
      () => sendCtl({ t: "resume" }),
    );

    const connect = () => {
      if (disposed) return;
      const url = wsURL(
        `/api/v1/sessions/${encodeURIComponent(session.id)}/term?cols=${term.cols}&rows=${term.rows}${shell ? `&shell=${encodeURIComponent(shell)}` : ""}`,
      );
      const sock = new WebSocket(url);
      sock.binaryType = "arraybuffer";
      ws = sock;
      // Keep the old screen up while reconnecting; the new attach replays
      // history, so clear only once it starts arriving.
      let fresh = true;
      sock.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => {
        if (fresh) {
          fresh = false;
          wm.reset();
          term.reset();
        }
        if (typeof ev.data === "string") {
          const m = JSON.parse(ev.data) as { t: string };
          if (m.t === "ready") {
            attempt = 0;
            report({ conn: "live" });
          } else if (m.t === "exit") {
            ended = true;
          }
          return;
        }
        const b = new Uint8Array(ev.data);
        wm.writing(b.length);
        term.write(b, () => wm.written(b.length));
      };
      sock.onclose = (ev) => {
        if (disposed || ws !== sock) return;
        if (ended || ev.code === 1000) {
          ended = true;
          report({ conn: "ended" });
          return;
        }
        report({ conn: "reconnecting" });
        retry = setTimeout(connect, backoff(attempt++));
      };
    };

    term.onData((d) => {
      if (ctrlRef.current && d.length === 1) {
        d = withCtrl(d);
        ctrlRef.current = false;
        setCtrl(false);
      }
      sendData(d);
    });
    term.onBinary((d) => sendData(Uint8Array.from(d, (c) => c.charCodeAt(0) & 255)));
    term.onResize(({ cols, rows }) => {
      report({ cols, rows });
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => sendCtl({ t: "resize", cols, rows }), 100);
    });

    const ro = new ResizeObserver(refit);
    ro.observe(el);
    const onVisible = () => {
      if (document.visibilityState !== "visible" || ended) return;
      if (!ws || ws.readyState > WebSocket.OPEN) {
        clearTimeout(retry);
        attempt = 0;
        report({ conn: "reconnecting" });
        connect();
      }
    };
    document.addEventListener("visibilitychange", onVisible);
    io.current = {
      send: (d) => {
        sendData(d);
        term.focus();
      },
      // As one block: the shell or the CLI does not run it line by line.
      paste: (d) => {
        term.paste(d);
        term.focus();
      },
      focus: () => term.focus(),
    };

    connect();
    term.focus();
    return () => {
      disposed = true;
      clearTimeout(retry);
      clearTimeout(resizeTimer);
      ro.disconnect();
      document.removeEventListener("visibilitychange", onVisible);
      el.removeEventListener("paste", onPaste, true);
      for (const t of ["dragover", "dragleave", "drop"] as const) el.removeEventListener(t, onDrag);
      for (const t of ["pointerdown", "pointerup", "keydown"] as const) el.removeEventListener(t, onTouch, true);
      osc.dispose();
      found.dispose();
      ws?.close(1000);
      termRef.current = fitRef.current = searchRef.current = null;
      term.dispose();
    };
  }, [session.id, shell, readOnly]);

  // A new text size reaches the terminal as it is: no new connection.
  useEffect(() => {
    const term = termRef.current;
    if (!term || term.options.fontSize === fontOf(termFontSize)) return;
    term.options.fontSize = fontOf(termFontSize);
    try {
      fitRef.current?.fit();
    } catch {
      /* hidden */
    }
  }, [termFontSize]);

  const find = (query: string, back: boolean, caseSensitive: boolean) => {
    const opts = {
      caseSensitive,
      decorations: {
        matchBackground: "#6b5414",
        matchOverviewRuler: "#f5b82e",
        activeMatchBackground: "#f5b82e",
        activeMatchColorOverviewRuler: "#ffffff",
      },
    };
    const s = searchRef.current;
    if (!s) return;
    const hit = back ? s.findPrevious(query, opts) : s.findNext(query, opts);
    if (!hit) setResults({ index: -1, count: 0 });
  };
  const closeFind = () => {
    setFinding(false);
    setResults(null);
    searchRef.current?.clearDecorations();
    io.current.focus();
  };
  // Everything printed: tmux keeps the CLI's scrollback; an extra shell has
  // only what the terminal holds.
  const allOutput = async () => (shell ? screenText() : (await api.output(session.id)).text.replace(/\s+$/, ""));
  const screenText = () => {
    const b = termRef.current?.buffer.active;
    if (!b) return "";
    const lines: string[] = [];
    for (let i = 0; i < b.length; i++) lines.push(b.getLine(i)?.translateToString(true) ?? "");
    return lines.join("\n").replace(/\s+$/, "");
  };
  const actions: PaletteEntry[] = [
    { id: "find", label: "Find in the terminal", hint: mac ? "⌘F" : "Ctrl+Shift+F" },
    { id: "all", label: "Search everything printed" },
    { id: "bigger", label: "Bigger text", hint: mac ? "⌘+" : "Ctrl++" },
    { id: "smaller", label: "Smaller text", hint: mac ? "⌘−" : "Ctrl+−" },
    { id: "reset", label: "Default text size", hint: mac ? "⌘0" : "Ctrl+0" },
    { id: "copy", label: "Copy everything in the terminal" },
    { id: "clear", label: "Clear the scrollback" },
    { id: "bottom", label: "Scroll to the bottom" },
    ...(readOnly
      ? []
      : [
          { id: "interrupt", label: "Interrupt (Ctrl+C)" },
          { id: "paste", label: "Paste" },
          { id: "attach", label: "Attach a file" },
          ...(onNewTab ? [{ id: "tab", label: "New terminal tab" }] : []),
        ]),
  ];
  const act = (id: string) => {
    const term = termRef.current;
    if (id === "find" || id === "bigger" || id === "smaller" || id === "reset") tool(id);
    else if (id === "all") setAll("");
    else if (id === "copy")
      void allOutput()
        .then(copyText)
        .then((ok) => (ok ? setCopied(true) : onError("Could not copy.")))
        .catch((e: Error) => onError(e.message));
    else if (id === "clear") term?.clear();
    else if (id === "bottom") term?.scrollToBottom();
    else if (id === "interrupt") io.current.send("\x03");
    else if (id === "paste") paste();
    else if (id === "attach") pick();
    else if (id === "tab") onNewTab?.();
    if (id !== "find" && id !== "all" && id !== "paste" && id !== "attach") io.current.focus();
  };

  const paste = () => {
    void readClipboard().then((c) => {
      if (c?.files.length) void attach(c.files);
      else if (c?.text) io.current.paste(c.text);
      else {
        if (!c)
          onError(`This browser does not let a button read the clipboard. Press ${mac ? "Cmd" : "Ctrl"}+V instead.`);
        io.current.focus();
      }
    });
  };
  const pick = () => void pickFiles().then((f) => attach(f));

  return (
    <>
      <div className="relative min-h-0 flex-1 bg-[var(--term-bg)]">
        <div ref={host} className="xterm-host absolute inset-0" />
        {finding ? (
          <FindBar
            onFind={find}
            onClose={closeFind}
            results={results}
            onAll={(q) => {
              closeFind();
              setAll(q);
            }}
          />
        ) : null}
        {all !== null ? (
          <OutputSearch
            load={allOutput}
            initial={all}
            onCopy={(line) => void copyText(line).then((ok) => ok && setCopied(true))}
            onClose={() => {
              setAll(null);
              io.current.focus();
            }}
          />
        ) : null}
        {palette ? (
          <TermPalette
            actions={actions}
            saved={termCommands}
            canType={!readOnly}
            onRun={(cmd) => io.current.send(cmd + "\r")}
            onAction={act}
            onSave={(cmd) => setPrefs({ termCommands: savedWith(termCommands, cmd) })}
            onRemove={(cmd) => setPrefs({ termCommands: savedWith(termCommands, cmd, true) })}
            onClose={() => {
              setPalette(false);
              io.current.focus();
            }}
          />
        ) : null}
        {conn !== "live" ? (
          <div
            className={cn(
              "pointer-events-none absolute inset-x-0 top-2 flex justify-center",
              conn === "ended" && "pointer-events-auto",
            )}
            role="status"
          >
            <span className="pop px-3 py-1 text-[12px] text-[var(--t2)]">
              {conn === "connecting" ? "Attaching…" : conn === "reconnecting" ? "Reconnecting…" : "Terminal closed"}
            </span>
          </div>
        ) : copied || sending ? (
          <div className="pointer-events-none absolute inset-x-0 top-2 flex justify-center" role="status">
            <span className="pop px-3 py-1 text-[12px] text-[var(--t2)]">
              {sending ? "Sending the file to the session…" : "Copied"}
            </span>
          </div>
        ) : null}
        {over ? <div className="drop-hint">Drop to attach</div> : null}
      </div>
      {readOnly || touch ? null : (
        <div className="hidden h-8 shrink-0 items-center gap-1 border-t border-[var(--line)] bg-[var(--panel)] px-2 md:flex">
          <button
            type="button"
            className="btn ghost sm"
            title="Ctrl+V also works, with text, screenshots and files"
            onPointerDown={(e) => e.preventDefault()}
            onClick={paste}
          >
            <Icon name="paste" size={13} /> Paste
          </button>
          <button
            type="button"
            className="btn ghost sm"
            title="Attach a file. It stays in the session for an hour, outside your project."
            onPointerDown={(e) => e.preventDefault()}
            onClick={pick}
          >
            <Icon name="upload" size={13} /> Attach
          </button>
          <span className="trunc ml-1 flex-1 text-[11px] text-[var(--t4)]">
            Select to copy · paste or drop text, screenshots and files
          </span>
          <button
            type="button"
            className="btn ghost sm"
            title={`Find (${mac ? "⌘F" : "Ctrl+Shift+F"})`}
            onPointerDown={(e) => e.preventDefault()}
            onClick={() => setFinding(true)}
          >
            <Icon name="search" size={13} /> Find
          </button>
          <span className="term-zoom" role="group" aria-label="Text size">
            <button
              type="button"
              className="btn ghost sm"
              aria-label="Smaller text"
              title={`Smaller text (${mac ? "⌘−" : "Ctrl+−"})`}
              onPointerDown={(e) => e.preventDefault()}
              onClick={() => tool("smaller")}
            >
              A−
            </button>
            <span className="n">{termFontSize}</span>
            <button
              type="button"
              className="btn ghost sm"
              aria-label="Bigger text"
              title={`Bigger text (${mac ? "⌘+" : "Ctrl++"})`}
              onPointerDown={(e) => e.preventDefault()}
              onClick={() => tool("bigger")}
            >
              A+
            </button>
          </span>
          <button
            type="button"
            className="btn ghost sm"
            title={`Commands (${mac ? "⌘⇧P" : "Ctrl+Shift+P"})`}
            onPointerDown={(e) => e.preventDefault()}
            onClick={() => setPalette(true)}
          >
            <Icon name="term" size={13} /> Commands
          </button>
        </div>
      )}
      <div className={cn("pb-safe bg-[var(--panel)]", !touch && "md:hidden", readOnly && "hidden")}>
        <KeyBar
          ctrl={ctrl}
          onCtrl={() => {
            ctrlRef.current = !ctrlRef.current;
            setCtrl(ctrlRef.current);
            io.current.focus();
          }}
          onKey={(b) => io.current.send(b)}
          onPaste={paste}
          onAttach={pick}
        />
      </div>
    </>
  );
}

/** The shell of Brine's machine, for the Brine page's Shell tab. */
export function MachineShell({ session, onError }: { session: Session; onError: (m: string) => void }) {
  const [, setTerm] = useState<TermState>({ cols: 0, rows: 0, conn: "connecting" });
  return session.status === "running" ? (
    <TerminalView key={session.id} session={session} onState={setTerm} onStep={() => {}} onError={onError} />
  ) : (
    <NotRunning session={session} onError={onError} />
  );
}
