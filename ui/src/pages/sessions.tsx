import { Cube, cn } from "../brand";
import { useEffect, useMemo, useState, type CSSProperties } from "react";
import { t } from "../lib/i18n";
import { api, type Usage } from "../lib/api";
import { copyOr } from "../lib/clipboard";
import { useFeed } from "../lib/feed";
import { filesPath, navigate, type Route, type View } from "../lib/router";
import {
  activityText,
  AGENT_PROJECT,
  ago,
  attentionFirst,
  CLI_LABEL,
  folderOf,
  folderScope,
  formatBytes,
  formatMem,
  phaseOf,
  plural,
  sortSessions,
  userSessions,
  type Changes,
  type Folder,
  type Phase,
  type Session,
} from "../lib/sessions";
import { CLI_COLOR, CliCube } from "../components/cli-cube";
import { DeleteSessionSheet, MoveSheet, NewSessionSheet } from "../components/dialogs";
import { AskBar } from "../components/ask-bar";
import { PRLink, PullRequestSheet, usePullRequest } from "../components/pull-request";
import { Icon } from "../components/icons";
import { ProjectUpdate } from "../components/project-update";
import { MenuButton } from "../components/menu";
import { useAccounts } from "../lib/accounts";
import { useReadOnly } from "../lib/me";
import { setMuted } from "../lib/notify";
import { usePrefs } from "../lib/prefs";
import { AppShell, NEW_SESSION_EVENT, PageTitle, setQuery, useQuery } from "../components/shell";
import { Meter, StatusChip } from "../components/status";

const FRESH_MS = 15_000;

type Filter = "all" | Phase;
const FILTERS: { key: Filter; label: string; test: (s: Session) => boolean }[] = [
  { key: "all", label: "All", test: () => true },
  { key: "waiting", label: "Waiting for you", test: (s) => phaseOf(s) === "waiting" },
  { key: "working", label: "Working", test: (s) => phaseOf(s) === "working" },
  { key: "done", label: "Done", test: (s) => phaseOf(s) === "done" },
  { key: "paused", label: "Paused", test: (s) => phaseOf(s) === "paused" },
  { key: "stopped", label: "Stopped", test: (s) => phaseOf(s) === "stopped" },
];

function useUsage(): Usage | null {
  const { sessions } = useFeed();
  const [u, setU] = useState<Usage | null>(null);
  const n = sessions.size;
  useEffect(() => {
    let live = true;
    const load = () =>
      api
        .storage()
        .then((x) => live && setU(x))
        .catch(() => {});
    void load();
    const t = setInterval(() => void load(), 60_000);
    return () => {
      live = false;
      clearInterval(t);
    };
  }, [n]);
  return u;
}

function viewTitle(v: View, folders: readonly Folder[]): string {
  switch (v.kind) {
    case "all":
      return "All sessions";
    case "live":
      return "Live sessions";
    case "unfiled":
      return "Unfiled";
    case "folder":
      return folders.find((f) => f.id === v.id)?.name ?? "Folder";
    case "project":
      return v.name;
  }
}

export function SessionsPage({ route, view, onError }: { route: Route; view: View; onError: (m: string) => void }) {
  const { sessions, projects, folders, loaded } = useFeed();
  const readOnly = useReadOnly();
  const q = useQuery().trim().toLowerCase();
  const usage = useUsage();
  const [filter, setFilter] = useState<Filter>("all");
  const [creating, setCreating] = useState(false);
  const github = useAccounts()?.find((a) => a.id === "github")?.connected ?? false;
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [moving, setMoving] = useState<Session | null>(null);

  useEffect(() => () => setQuery(""), []);
  const canCreate = !readOnly && (projects.length > 0 || github);
  useEffect(() => {
    if (!canCreate) return;
    // "/?new=1" opens the new session dialog (the desktop menu bar links here).
    if (new URLSearchParams(location.search).get("new") === "1") {
      history.replaceState(null, "", location.pathname);
      setCreating(true);
    }
    const onNew = () => setCreating(true);
    window.addEventListener(NEW_SESSION_EVENT, onNew);
    return () => window.removeEventListener(NEW_SESSION_EVENT, onNew);
  }, [canCreate]);

  const inView = useMemo(() => {
    const all = attentionFirst(sortSessions(userSessions(sessions)));
    let scoped: Session[];
    switch (view.kind) {
      case "live":
        scoped = all.filter((s) => s.status === "running");
        break;
      case "unfiled":
        scoped = all.filter((s) => !folderOf(s, projects));
        break;
      case "folder": {
        const scope = folderScope(view.id, folders);
        scoped = all.filter((s) => scope.has(folderOf(s, projects)));
        break;
      }
      case "project":
        scoped = all.filter((s) => s.project === view.name);
        break;
      default:
        scoped = all;
    }
    return q ? scoped.filter((s) => `${s.name} ${s.project} ${s.branch} ${s.cli}`.toLowerCase().includes(q)) : scoped;
  }, [sessions, projects, folders, view, q]);

  const shown = inView.filter(FILTERS.find((f) => f.key === filter)!.test);
  const running = inView.filter((s) => s.status === "running").length;
  const waiting = inView.filter((s) => phaseOf(s) === "waiting").length;

  // Group by folder on "All sessions"; a folder view groups by subfolder.
  const groups = useMemo(() => {
    const parentOf = (id: string) => folders.find((f) => f.id === id)?.parent_id ?? "";
    const groupKey = (s: Session): string => {
      const f = folderOf(s, projects);
      if (view.kind === "all") return f ? parentOf(f) || f : "";
      if (view.kind === "folder") return f;
      return "*";
    };
    const m = new Map<string, Session[]>();
    for (const s of shown) {
      const k = groupKey(s);
      m.set(k, [...(m.get(k) ?? []), s]);
    }
    const name = (k: string) =>
      k === "" ? "Unfiled" : k === "*" ? "" : (folders.find((f) => f.id === k)?.name ?? "Folder");
    const order = (k: string) => (k === "" ? "￿" : name(k).toLowerCase());
    return [...m.entries()]
      .map(([k, list]) => ({ key: k, name: name(k), list }))
      .sort((a, b) => order(a.key).localeCompare(order(b.key)));
  }, [shown, folders, projects, view]);
  const grouped =
    groups.length > 1 || (groups[0] && groups[0].key !== "*" && view.kind === "all" && folders.length > 0);

  const title = viewTitle(view, folders);
  const viewed = view.kind === "project" ? projects.find((p) => p.name === view.name) : undefined;
  const viewKey = `${view.kind}:${view.kind === "folder" ? view.id : view.kind === "project" ? view.name : ""}`;
  const summary = loaded
    ? `${plural(inView.length, "session")} · ${running} live${waiting ? ` · ${waiting} waiting for you` : ""}`
    : t("loading…");

  return (
    <AppShell
      route={route}
      onError={onError}
      title={<PageTitle sub={summary}>{title}</PageTitle>}
      actions={
        <div className="flex items-center gap-3">
          <span className="sub hidden md:inline">
            {loaded ? (
              <>
                {plural(inView.length, "session")} · <span className="c-green">{running} live</span>
                {waiting ? (
                  <>
                    {" "}
                    · <span className="c-wait">{waiting} waiting for you</span>
                  </>
                ) : null}
              </>
            ) : null}
          </span>
          {canCreate ? (
            <button type="button" className="btn primary" onClick={() => setCreating(true)}>
              <Icon name="plus" size={15} stroke={2.2} />
              <span className="hidden sm:inline">New session</span>
            </button>
          ) : null}
        </div>
      }
    >
      {!loaded ? (
        <SkeletonList />
      ) : projects.length === 0 ? (
        <NoProjects onGitHub={github && !readOnly ? () => setCreating(true) : undefined} />
      ) : (
        <div key={viewKey} className="view-in">
          {viewed && viewed.name !== AGENT_PROJECT ? (
            <div className="mb-3">
              <ProjectUpdate key={viewed.id} project={viewed} />
              <button
                type="button"
                className="card mt-2 flex w-full items-center gap-3 p-3.5 text-left"
                onClick={() => navigate(filesPath(viewed.name))}
              >
                <Icon name="file" size={16} className="text-[var(--t3)]" />
                <span className="min-w-0 flex-1">
                  <span className="h3 block text-[13.5px]">Files</span>
                  <span className="sub mt-0.5 block">
                    Edit the project&rsquo;s main by hand, and its .env files, which stay out of git.
                  </span>
                </span>
                <Icon name="chevron" size={14} className="text-[var(--t4)]" />
              </button>
            </div>
          ) : null}
          <div
            className="mb-3 flex items-center gap-2 overflow-x-auto pb-1 [scrollbar-width:none]"
            role="toolbar"
            aria-label="Filter sessions"
          >
            {FILTERS.map((f) => (
              <button
                key={f.key}
                type="button"
                className="pill"
                aria-pressed={filter === f.key}
                onClick={() => setFilter(f.key)}
              >
                {f.label} <span className="n">{inView.filter(f.test).length}</span>
              </button>
            ))}
            {q ? (
              <button type="button" className="pill" onClick={() => setQuery("")}>
                “{q}” <Icon name="x" size={12} />
              </button>
            ) : null}
          </div>
          {shown.length === 0 ? (
            <EmptyState filtered={inView.length > 0 || !!q} onNew={() => setCreating(true)} />
          ) : (
            groups.map((g) => (
              <section key={g.key} aria-label={g.name || title}>
                {grouped && g.name ? (
                  <h2 className="mt-3 mb-1 flex h-9 items-center gap-2 first:mt-0">
                    <Icon name="folder" size={15} className="text-[var(--t4)]" />
                    <span className="h3 text-[14px]">{g.name}</span>
                    <span className="mono text-[11px] text-[var(--t4)]">{g.list.length}</span>
                    {g.list.some((s) => phaseOf(s) === "waiting") ? (
                      <span className="chip waiting sm">
                        <i className="dot" />
                        {g.list.filter((s) => phaseOf(s) === "waiting").length} waiting
                      </span>
                    ) : null}
                  </h2>
                ) : null}
                <ul className="grid gap-3 grid-cols-[repeat(auto-fill,minmax(min(100%,300px),1fr))]">
                  {g.list.map((s, i) => (
                    <li key={s.id} className="card-in min-w-0" style={{ "--i": i } as CSSProperties}>
                      <SessionCard
                        session={s}
                        disk={usage?.sessions[s.id]}
                        onError={onError}
                        onDelete={() => setDeleting(s)}
                        onMove={() => setMoving(s)}
                      />
                    </li>
                  ))}
                  {g === groups[groups.length - 1] && filter === "all" && !q ? (
                    <li className={readOnly ? "hidden" : "hidden sm:block"}>
                      <button
                        type="button"
                        onClick={() => setCreating(true)}
                        className="flex h-full min-h-40 w-full flex-col items-center justify-center gap-1.5 rounded-[var(--r-lg)] border border-dashed border-[var(--line-2)] text-[var(--t2)] transition-colors hover:bg-[rgb(var(--ink)/0.03)]"
                      >
                        <span className="flex items-center gap-2 text-[13.5px]">
                          <Icon name="plus" size={15} /> New session
                        </span>
                        <span className="sub">Pick a project and a CLI</span>
                      </button>
                    </li>
                  ) : null}
                </ul>
              </section>
            ))
          )}
        </div>
      )}

      {creating ? (
        <NewSessionSheet
          projects={projects}
          initialProject={view.kind === "project" ? view.name : undefined}
          onClose={() => setCreating(false)}
          onError={onError}
        />
      ) : null}
      {deleting ? <DeleteSessionSheet session={deleting} onClose={() => setDeleting(null)} onError={onError} /> : null}
      {moving ? (
        <MoveSheet
          what={moving.name}
          current={moving.folder_id ?? ""}
          folders={folders}
          onMove={(f) => api.moveSession(moving.id, f)}
          onClose={() => setMoving(null)}
        />
      ) : null}
    </AppShell>
  );
}

function SessionCard({
  session: s,
  disk,
  onError,
  onDelete,
  onMove,
}: {
  session: Session;
  disk?: number;
  onError: (m: string) => void;
  onDelete: () => void;
  onMove: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [prOpen, setPROpen] = useState(false);
  const [pr, setPR] = usePullRequest(s);
  const readOnly = useReadOnly();
  const prefs = usePrefs();
  const muted = prefs.mutes.includes(s.id);
  const fresh = Date.now() - Date.parse(s.created_at) < FRESH_MS;
  const running = s.status === "running";
  const idle = !running && s.status !== "creating";
  const open = () => navigate(`/s/${encodeURIComponent(s.name)}`);
  const act = async (a: "pause" | "resume" | "stop" | "start") => {
    setBusy(true);
    try {
      await api.action(s.id, a);
    } catch (e) {
      onError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const primary =
    s.status === "running"
      ? ({ a: "pause", icon: "pause", label: "Pause" } as const)
      : s.status === "paused"
        ? ({ a: "resume", icon: "play", label: "Resume" } as const)
        : s.status === "stopped" || s.status === "error"
          ? ({ a: "start", icon: "play", label: "Start" } as const)
          : null;

  return (
    <article
      className={cn("card sess h-full", idle && "idle", running && s.attention === "waiting" && "needs")}
      style={{ "--cli": CLI_COLOR[s.cli] } as CSSProperties}
    >
      <div className="flex items-start gap-[11px]">
        <CliCube cli={s.cli} status={s.status} fresh={fresh} />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-[7px]">
            <h3 className="name trunc">
              <button
                type="button"
                className="trunc block max-w-full cursor-pointer p-0 text-left hover:underline disabled:cursor-default disabled:no-underline"
                style={{ font: "inherit", color: "inherit", background: "none", border: 0 }}
                onClick={open}
                disabled={s.status === "creating"}
                title={s.name}
              >
                {s.name}
              </button>
            </h3>
            {s.project === AGENT_PROJECT ? (
              <span className="tag" title="The Brine agent: it drives your other sessions">
                agent
              </span>
            ) : null}
            {s.created_by === "orchestrator" ? (
              <span className="tag" title="Started by Ask Brine">
                brine
              </span>
            ) : null}
          </div>
          <p className="sub trunc">
            {CLI_LABEL[s.cli]} · {s.project}
          </p>
          <p className="branch">
            <Icon name="branch" size={12} />
            <span className="trunc">{s.branch}</span>
          </p>
        </div>
        <StatusChip session={s} />
      </div>
      {s.error ? (
        <div className="act c-red" title={s.error}>
          <span className="trunc">{s.error}</span>
        </div>
      ) : (
        <CardStatus session={s} onError={onError} pr={pr} onOpenPR={readOnly ? undefined : () => setPROpen(true)} />
      )}
      <div className={cn("meters", !running && "off")}>
        {running && s.stats ? (
          <>
            <Meter name="cpu" value={s.stats.CPUPercent / 2} label={`${s.stats.CPUPercent.toFixed(0)}%`} />
            <Meter
              name="mem"
              value={s.stats.MemLimit ? (100 * s.stats.MemBytes) / s.stats.MemLimit : 0}
              label={formatMem(s.stats.MemBytes)}
            />
          </>
        ) : (
          <>
            <Meter name="cpu" value={0} label="–" />
            <Meter name="mem" value={0} label="–" />
          </>
        )}
        {disk !== undefined ? (
          <span className="meter ml-auto">
            <span className="k">disk</span>
            <span className="v">{formatBytes(disk)}</span>
          </span>
        ) : null}
      </div>
      <div className="foot">
        <button type="button" className="open" onClick={open} disabled={s.status === "creating"}>
          <Icon name="term" size={15} />
          {running ? "Open terminal" : "Open"}
        </button>
        <span className="flex-1" />
        {muted ? (
          <span className="t4 mr-1 inline-flex" title="Muted on this device">
            <Icon name="bell-off" size={14} />
          </span>
        ) : null}
        {primary && !readOnly ? (
          <button
            type="button"
            className="icon-btn"
            title={primary.label}
            aria-label={`${primary.label} ${s.name}`}
            disabled={busy}
            onClick={() => void act(primary.a)}
          >
            <Icon name={primary.icon} size={15} />
          </button>
        ) : null}
        {(s.status === "running" || s.status === "paused") && !readOnly ? (
          <button
            type="button"
            className="icon-btn"
            title="Stop"
            aria-label={`Stop ${s.name}`}
            disabled={busy}
            onClick={() => void act("stop")}
          >
            <Icon name="stop" size={14} />
          </button>
        ) : null}
        <MenuButton
          label={`More for ${s.name}`}
          items={[
            {
              label: muted ? "Unmute on this device" : "Mute on this device",
              icon: muted ? "bell" : "bell-off",
              onSelect: () => void setMuted(prefs, s.id, !muted).catch((e: Error) => onError(e.message)),
            },
            ...(readOnly
              ? []
              : [
                  "sep" as const,
                  { label: "Move to folder…", icon: "folder" as const, onSelect: onMove },
                  ...(s.project === AGENT_PROJECT
                    ? []
                    : [
                        {
                          label: pr ? "Open pull request again…" : "Open pull request…",
                          icon: "upload" as const,
                          onSelect: () => setPROpen(true),
                        },
                      ]),
                  {
                    label: "Copy attach command",
                    icon: "copy" as const,
                    onSelect: () => copyOr(`brine attach ${s.name}`, onError),
                  },
                  "sep" as const,
                  ...(s.status === "creating"
                    ? []
                    : [{ label: "Delete…", icon: "trash" as const, danger: true, onSelect: onDelete }]),
                ]),
          ]}
        />
      </div>
      {prOpen ? <PullRequestSheet session={s} onClose={() => setPROpen(false)} onOpened={setPR} /> : null}
    </article>
  );
}

/** The line under a card's title: the prompt it waits on, what it does, what it changed. */
function CardStatus({
  session: s,
  onError,
  pr,
  onOpenPR,
}: {
  session: Session;
  onError: (m: string) => void;
  pr: string;
  /** Left out when this device may not change anything. */
  onOpenPR?: () => void;
}) {
  const phase = phaseOf(s);
  const changes = useChanges(phase === "done" ? s : null);
  const act = s.activity ? activityText(s.activity) : null;

  if (phase === "waiting") return <AskBar session={s} onError={onError} />;
  if (phase === "working" && act)
    return (
      <div className="act working">
        <span className="trunc" title={`${act.verb} ${act.detail}`}>
          <b>{act.verb}</b> {act.detail}
        </span>
      </div>
    );
  if (phase === "done")
    return (
      <div className="act">
        <span className="trunc">{changes ? changesText(changes) : "Finished its turn"}</span>
        {pr ? (
          <PRLink url={pr} />
        ) : onOpenPR && changes && changes.commits > 0 && s.project !== AGENT_PROJECT ? (
          <button type="button" className="btn sm" onClick={onOpenPR}>
            <Icon name="upload" size={13} />
            Open pull request
          </button>
        ) : null}
      </div>
    );
  if (phase === "paused")
    return (
      <div className="act">
        <span className="trunc">Paused {ago(s.updated_at)} · frozen, 0% CPU</span>
      </div>
    );
  if (phase === "stopped" && s.status !== "error")
    return (
      <div className="act">
        <span className="trunc">Stopped {ago(s.updated_at)} · branch kept</span>
      </div>
    );
  return null;
}

function changesText(c: Changes) {
  const files = c.files + c.untracked;
  if (files === 0 && c.commits === 0) return "Finished its turn · no changes";
  return (
    <>
      {files} {files === 1 ? "file" : "files"} · <span className="c-green">+{c.insertions}</span>{" "}
      <span className="c-red">−{c.deletions}</span>
      {c.commits ? ` · ${c.commits} ${c.commits === 1 ? "commit" : "commits"}` : ""} · ready to publish
    </>
  );
}

/** What a finished session changed, fetched again each time it finishes a turn. */
function useChanges(s: Session | null): Changes | null {
  const [c, setC] = useState<Changes | null>(null);
  const key = s ? `${s.id}|${s.attention_at ?? ""}` : "";
  useEffect(() => {
    if (!key) return;
    let live = true;
    api
      .changes(key.split("|")[0]!)
      .then((x) => live && setC(x))
      .catch(() => live && setC(null));
    return () => {
      live = false;
    };
  }, [key]);
  return key ? c : null;
}

function NoProjects({ onGitHub }: { onGitHub?: () => void }) {
  return (
    <section className="mx-auto mt-16 max-w-sm text-center">
      <div className="flex justify-center gap-3 opacity-90">
        {(["claude", "codex", "gemini"] as const).map((c) => (
          <Cube key={c} color={CLI_COLOR[c]} size={34} />
        ))}
      </div>
      <h2 className="h1 mt-6">Add your first project</h2>
      <p className="sub mt-2 text-[13px]">
        A git repository on this computer. Every session works on its own copy, on its own branch.
      </p>
      {onGitHub ? (
        <button type="button" className="btn primary lg mt-6" onClick={onGitHub}>
          Start on a GitHub repository <Icon name="chev-r" size={15} />
        </button>
      ) : (
        <button type="button" className="btn primary lg mt-6" onClick={() => navigate("/welcome")}>
          Set up Brine <Icon name="chev-r" size={15} />
        </button>
      )}
    </section>
  );
}

function EmptyState({ filtered, onNew }: { filtered: boolean; onNew: () => void }) {
  const readOnly = useReadOnly();
  return (
    <section className="mx-auto mt-14 max-w-sm text-center">
      <div className="flex justify-center gap-3 opacity-80">
        {(["claude", "codex", "shell"] as const).map((c) => (
          <Cube key={c} color={CLI_COLOR[c]} size={30} />
        ))}
      </div>
      <h2 className="h2 mt-6">{filtered ? "Nothing matches" : "No sessions here yet"}</h2>
      <p className="sub mt-2">
        {filtered
          ? "Try another filter or search."
          : "Start an agent. It gets its own isolated machine in about a second."}
      </p>
      {filtered || readOnly ? null : (
        <button type="button" className="btn primary mt-6" onClick={onNew}>
          <Icon name="plus" size={15} /> New session
        </button>
      )}
    </section>
  );
}

function SkeletonList() {
  return (
    <ul className="grid gap-3 grid-cols-[repeat(auto-fill,minmax(min(100%,300px),1fr))]" aria-hidden>
      {[0, 1, 2].map((i) => (
        <li key={i} className="card skeleton h-40" />
      ))}
    </ul>
  );
}
