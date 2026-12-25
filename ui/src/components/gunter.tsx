// The Gunter tab (lib/gunter.ts, docs/gunter-tab.md): Gunter's status and
// switch, its mode per project, the MCP servers it guards, its tool reviews,
// kill switches, audits, vendors and log, and the fixes waiting on you.
// Everything that comes from Gunter, an MCP server or a session is shown as
// plain text: never as HTML, never as a link.
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { cn } from "../brand";
import { api, ApiError, imageNotReady, isMissingImageText } from "../lib/api";
import { useFeedEvent } from "../lib/feed";
import {
  fixNeedsYou,
  gunter,
  serverNameOK,
  splitCommand,
  useGunter,
  type GunterFix,
  type GunterMode,
  type GunterStatus,
} from "../lib/gunter";
import { useReadOnly } from "../lib/me";
import type { Route } from "../lib/router";
import { ago, userProjects } from "../lib/sessions";
import { reportFile, reportMarkdown, saveText, type AuditReport } from "../lib/gunter-report";
import { ConfirmSheet } from "./dialogs";
import { GunterIntro, GunterLogo, GunterProgress } from "./gunter-intro";
import { ReportView } from "./gunter-report";
import { Icon } from "./icons";
import { Markdown } from "./markdown";
import { Mascot } from "./mascot";
import { Sheet } from "./sheet";
import { AppShell, PageTitle } from "./shell";
import { Switch } from "./status";

type OnError = (m: string) => void;

// ---------- the menu

export function GunterNav({ current, go }: { current: boolean; go: (path: string) => void }) {
  const st = useGunter();
  if (!st || st === "off") return null;
  const dot = st.enabled && (st.state === "unreachable" || st.state === "failed");
  return (
    <button type="button" className="nav" aria-current={current ? "page" : undefined} onClick={() => go("/gunter")}>
      <Mascot who="gunter" size={11} busy={st.enabled && st.state === "ready"} className="nav-mascot" />
      <span className="trunc">Gunter</span>
      {dot ? (
        <span
          className="ml-auto h-2 w-2 shrink-0 rounded-full bg-[var(--danger)]"
          role="img"
          title="Gunter is on but not reachable"
          aria-label="Gunter is on but not reachable"
        />
      ) : null}
    </button>
  );
}

// ---------- the page

const TABS = [
  { id: "overview", label: "Overview" },
  { id: "fixes", label: "Fixes" },
  { id: "tools", label: "Tools" },
  { id: "audits", label: "Audits" },
  { id: "vendors", label: "Vendors" },
  { id: "log", label: "Log" },
] as const;
type Tab = (typeof TABS)[number]["id"];

export function GunterPage({ route, onError }: { route: Route; onError: OnError }) {
  const st = useGunter();
  const [tab, setTab] = useState<Tab>("overview");
  const title = <PageTitle sub="MCP firewall and security audits">Gunter</PageTitle>;
  let body;
  if (st === null) body = <div className="m-3 card h-60 animate-pulse opacity-60 lg:m-0" />;
  else if (st === "off")
    body = (
      <div className="card p-6">
        <p className="h3">Gunter is not offered by this Brine</p>
        <p className="sub mt-1">Its container runtime cannot run apps.</p>
      </div>
    );
  else if (!st.installed) body = <GunterIntro s={st} onError={onError} />;
  else {
    const live = st.installed && st.state === "ready";
    body = (
      <div className="flex flex-col gap-4">
        <StatusCard s={st} onError={onError} />
        <div className="seg max-w-full self-start overflow-x-auto" role="group" aria-label="Gunter's sections">
          {TABS.map((t) => (
            <button key={t.id} type="button" aria-pressed={tab === t.id} onClick={() => setTab(t.id)}>
              {t.label}
            </button>
          ))}
        </div>
        {tab === "overview" ? (
          <>
            <ProjectsCard s={st} onError={onError} />
            <ServersCard s={st} onError={onError} />
          </>
        ) : tab === "fixes" ? (
          <FixesCard s={st} onError={onError} />
        ) : !live ? (
          <div className="card p-4">
            <p className="sub">Gunter must be on and running to show this.</p>
          </div>
        ) : tab === "tools" ? (
          <ToolsCard s={st} onError={onError} />
        ) : tab === "audits" ? (
          <AuditsCard s={st} onError={onError} />
        ) : tab === "vendors" ? (
          <VendorsCard s={st} onError={onError} />
        ) : (
          <LogCard />
        )}
      </div>
    );
  }
  return (
    <AppShell route={route} title={title} onError={onError}>
      <div className="mx-auto w-full max-w-4xl p-3 pb-24 lg:p-0 lg:pb-8">{body}</div>
    </AppShell>
  );
}

function stateText(s: GunterStatus): string {
  switch (s.state) {
    case "absent":
      return "Not installed";
    case "installing":
      return "Installing…";
    case "off":
      return "Off: sessions work as without Gunter";
    case "starting":
      return "Starting…";
    case "ready":
      return "On: guarded sessions reach their servers through Gunter";
    case "unreachable":
      return "On but not reachable: guarded servers are denied";
    case "old-image":
      return "Brine's session image is too old for Gunter";
    case "failed":
      return "Could not start";
  }
  return s.state;
}

function Card({
  title,
  sub,
  right,
  children,
}: {
  title: string;
  sub?: string;
  right?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <section className="card p-4" aria-label={title}>
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1">
          <p className="h3 text-[14px]">{title}</p>
          {sub ? <p className="sub mt-0.5">{sub}</p> : null}
        </div>
        {right}
      </div>
      {children ? <div className="mt-3">{children}</div> : null}
    </section>
  );
}

/** Runs an action, says its error, and keeps a busy mark meanwhile. */
function useAct(onError: OnError) {
  const [busy, setBusy] = useState(false);
  const act = useCallback(
    (p: () => Promise<unknown>) => {
      setBusy(true);
      return p()
        .catch((e: Error) => onError(e.message))
        .finally(() => setBusy(false));
    },
    [onError],
  );
  return { busy, act };
}

function StatusCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const { busy, act } = useAct(onError);
  const manage = s.can_manage;
  const [remove, setRemove] = useState<null | "keep" | "delete">(null);
  const bad = s.state === "unreachable" || s.state === "failed" || s.state === "old-image";
  const p = s.install;
  return (
    <section className="card gunter-head p-4" aria-label="Gunter">
      <div className="mb-3 flex items-center gap-3.5">
        <GunterLogo className="size-12 shrink-0" />
        <div className="min-w-0 flex-1">
          <p className="h3 text-[15px]">Gunter</p>
          <p className="sub mt-0.5 flex items-baseline gap-2">
            <i className={cn("gunter-dot", bad ? "bad" : s.state === "ready" && "on")} aria-hidden />
            <span>{stateText(s)}</span>
          </p>
        </div>
        {manage ? (
          <Switch
            on={s.enabled}
            label="Gunter"
            disabled={busy}
            onChange={(v) => void act(() => gunter.setEnabled(v))}
          />
        ) : null}
      </div>
      {s.message && bad ? (
        <p className="c-red font-mono text-[11.5px]">{isMissingImageText(s.message) ? imageNotReady() : s.message}</p>
      ) : null}
      {s.health?.killed ? (
        <p className="c-red text-[12.5px]">The global kill switch is on: every call is denied.</p>
      ) : null}
      {s.health?.policy_error ? (
        <p className="c-red text-[12.5px]">Gunter's policy has an error, so every call is denied.</p>
      ) : null}
      <p className="t4 text-[12px]">
        {s.version ? `Version ${s.version}` : "No version installed"}
        {s.external ? " · run from BRINE_GUNTER_BIN" : ""}
      </p>
      {p && (p.phase === "download" || p.phase === "install") ? (
        <div className="mt-2">
          <GunterProgress job={p} />
        </div>
      ) : null}
      {p?.phase === "failed" && p.error ? <p className="c-red mt-1 font-mono text-[11.5px]">{p.error}</p> : null}
      {manage ? (
        <div className="mt-3 flex flex-wrap gap-2">
          {s.state === "installing" ? (
            <button type="button" className="btn sm" disabled={busy} onClick={() => void act(gunter.cancel)}>
              Cancel
            </button>
          ) : !s.external && s.pinned && s.update ? (
            <button type="button" className="btn sm primary" disabled={busy} onClick={() => void act(gunter.install)}>
              {`Update to ${s.pinned}`}
            </button>
          ) : null}
          {s.installed && s.enabled ? (
            <button type="button" className="btn sm" disabled={busy} onClick={() => void act(gunter.restart)}>
              <Icon name="refresh" size={13} /> Restart
            </button>
          ) : null}
          {s.installed && !s.external ? (
            <button type="button" className="btn sm" disabled={busy} onClick={() => setRemove("keep")}>
              <Icon name="trash" size={13} /> Remove
            </button>
          ) : null}
        </div>
      ) : null}
      {remove ? (
        <Sheet title="Remove Gunter?" onClose={() => setRemove(null)}>
          <p className="mb-4 text-[13px] leading-relaxed text-[var(--t2)]">
            Its container and program go. Sessions then work as without Gunter. Its data holds its pins, findings,
            lessons and log.
          </p>
          <label className="mb-4 flex items-center gap-2 text-[13px]">
            <input
              type="checkbox"
              checked={remove === "delete"}
              onChange={(e) => setRemove(e.target.checked ? "delete" : "keep")}
            />
            Also delete Gunter's data
          </label>
          <button
            type="button"
            className="btn lg danger-solid w-full"
            onClick={() => {
              const d = remove === "delete";
              setRemove(null);
              void act(() => gunter.remove(d));
            }}
          >
            Remove Gunter
          </button>
        </Sheet>
      ) : null}
    </section>
  );
}

const MODES: { id: GunterMode; label: string; title: string }[] = [
  { id: "off", label: "Off", title: "Sessions of this project work as without Gunter" },
  { id: "find", label: "Find", title: "Gunter guards the servers and finds problems" },
  { id: "fix", label: "Fix", title: "Gunter also opens sessions that fix what it finds" },
];

const CLIS = ["claude", "codex", "gemini", "antigravity"];

function ProjectsCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const { busy, act } = useAct(onError);
  const projects = userProjects(s.projects ?? []);
  return (
    <Card
      title="Projects"
      sub="Turn Gunter on per project. Off: its sessions are exactly as without Gunter. On and Gunter down: its guarded servers are denied."
    >
      {projects.length === 0 ? <p className="sub">No projects to turn Gunter on for. Add one under Projects.</p> : null}
      <ul className="flex flex-col gap-3">
        {projects.map((p) => (
          <li key={p.id} className="flex flex-wrap items-center gap-2">
            <div className="min-w-0 flex-1">
              <p className="trunc text-[13px] font-medium">{p.name}</p>
              <p className="t4 trunc font-mono text-[11px]">{p.path}</p>
              {p.problem ? <p className="c-red text-[11.5px]">{p.problem}</p> : null}
            </div>
            <div className="seg" role="group" aria-label={`Gunter for ${p.name}`}>
              {MODES.map((m) => (
                <button
                  key={m.id}
                  type="button"
                  title={m.title}
                  aria-pressed={(p.mode || "off") === m.id}
                  disabled={busy || !s.can_manage || (!!p.problem && m.id !== "off")}
                  onClick={() => void act(() => gunter.setProject(p.id, m.id))}
                >
                  {m.label}
                </button>
              ))}
            </div>
          </li>
        ))}
      </ul>
      <div className="mt-4 flex items-center gap-3">
        <p className="sub flex-1">The CLI of the sessions that fix what Gunter finds</p>
        <select
          className="field h-8 w-auto"
          aria-label="CLI of fix sessions"
          value={s.fix_cli}
          disabled={busy || !s.can_manage}
          onChange={(e) => void act(() => gunter.setFixCLI(e.target.value))}
        >
          {CLIS.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>
      </div>
    </Card>
  );
}

function ServersCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const { busy, act } = useAct(onError);
  const [adding, setAdding] = useState(false);
  const [del, setDel] = useState<string | null>(null);
  const servers = s.servers ?? [];
  return (
    <Card
      title="Guarded MCP servers"
      sub="Servers the sessions of projects with Gunter on reach only through it. Brine's own servers do not change."
      right={
        s.can_manage ? (
          <button type="button" className="btn sm" onClick={() => setAdding(true)}>
            <Icon name="plus" size={13} /> Add
          </button>
        ) : null
      }
    >
      {servers.length === 0 ? <p className="sub">No servers yet.</p> : null}
      <ul className="flex flex-col gap-2">
        {servers.map((x) => (
          <li key={x.name} className="flex items-center gap-2">
            <div className="min-w-0 flex-1">
              <p className="text-[13px] font-medium">{x.name}</p>
              <p className="t4 trunc font-mono text-[11px]">{x.upstream ?? (x.command ?? []).join(" ")}</p>
            </div>
            {x.has_token ? <span className="t4 text-[11px]">With a token</span> : null}
            {s.can_manage ? (
              <button
                type="button"
                className="btn sm ghost"
                aria-label={`Remove ${x.name}`}
                disabled={busy}
                onClick={() => setDel(x.name)}
              >
                <Icon name="trash" size={13} />
              </button>
            ) : null}
          </li>
        ))}
      </ul>
      {adding ? <ServerSheet onClose={() => setAdding(false)} onError={onError} /> : null}
      {del ? (
        <ConfirmSheet
          title={`Remove ${del}?`}
          body="Sessions will no longer get this server. Its token is deleted from Brine's vault."
          action="Remove"
          danger
          onConfirm={() => void act(() => gunter.deleteServer(del))}
          onClose={() => setDel(null)}
        />
      ) : null}
    </Card>
  );
}

function ServerSheet({ onClose, onError }: { onClose: () => void; onError: OnError }) {
  const [name, setName] = useState("");
  const [kind, setKind] = useState<"http" | "command">("http");
  const [where, setWhere] = useState("");
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const ok = serverNameOK(name) && where.trim() !== "";
  const save = () => {
    setBusy(true);
    const body =
      kind === "http"
        ? { upstream: where.trim(), token: token || undefined }
        : { command: splitCommand(where), token: token || undefined };
    gunter
      .putServer(name, body)
      .then(onClose)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  return (
    <Sheet title="Add a guarded server" onClose={onClose}>
      <div className="flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-[12.5px]">
          Name
          <input className="field mono" value={name} placeholder="github" onChange={(e) => setName(e.target.value)} />
        </label>
        {name && !serverNameOK(name) ? (
          <p className="c-red text-[11.5px]">Letters, digits, - and _ only; not brine or browser.</p>
        ) : null}
        <div className="seg self-start" role="group" aria-label="How Gunter reaches it">
          <button type="button" aria-pressed={kind === "http"} onClick={() => setKind("http")}>
            Address (HTTP)
          </button>
          <button type="button" aria-pressed={kind === "command"} onClick={() => setKind("command")}>
            Command
          </button>
        </div>
        <label className="flex flex-col gap-1 text-[12.5px]">
          {kind === "http" ? "Address" : "Command, run in Gunter's container"}
          <input
            className="field mono"
            value={where}
            placeholder={kind === "http" ? "https://mcp.example.com/mcp" : "npx -y some-mcp-server"}
            onChange={(e) => setWhere(e.target.value)}
          />
        </label>
        <label className="flex flex-col gap-1 text-[12.5px]">
          Token (optional)
          <input
            className="field mono"
            type="password"
            autoComplete="off"
            value={token}
            onChange={(e) => setToken(e.target.value)}
          />
        </label>
        <p className="t4 text-[11.5px]">Kept in Brine's vault and given only to Gunter, never to a session.</p>
        <button type="button" className="btn lg primary" disabled={!ok || busy} onClick={save}>
          Add server
        </button>
      </div>
    </Sheet>
  );
}

// ---------- fixes

const FIX_STATUS: Record<string, string> = {
  fixing: "A session is fixing it",
  waiting: "The session stopped without a commit",
  retesting: "Gunter is testing the fix",
  ready: "Ready for your review",
  needs_human: "Needs a person",
  approved: "Approved",
  cancelled: "Rejected",
};

function FixesCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const [fixes, setFixes] = useState<GunterFix[] | null>(null);
  const load = useCallback(() => {
    api
      .gunterFixes()
      .then((r) => setFixes(r.fixes ?? []))
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(load, [load]);
  useFeedEvent("gunter.fix", load);
  if (fixes === null) return <div className="card h-40 animate-pulse opacity-60" />;
  const list = [...fixes].sort(
    (a, b) => Number(fixNeedsYou(b)) - Number(fixNeedsYou(a)) || b.updated.localeCompare(a.updated),
  );
  return (
    <Card
      title="Fixes"
      sub="In fix mode, Gunter asks Brine for a session per serious finding. Nothing is merged or pushed until you confirm it."
    >
      {list.length === 0 ? <p className="sub">No fixes yet.</p> : null}
      <ul className="flex flex-col gap-3">
        {list.map((f) => (
          <FixItem key={f.job} f={f} manage={s.can_manage} onError={onError} onChange={load} />
        ))}
      </ul>
    </Card>
  );
}

function FixItem({
  f,
  manage,
  onError,
  onChange,
}: {
  f: GunterFix;
  manage: boolean;
  onError: OnError;
  onChange: () => void;
}) {
  const { busy, act } = useAct(onError);
  const readOnly = useReadOnly();
  const [diff, setDiff] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<null | "merge" | "pr" | "reject">(null);
  const done = f.status === "approved" || f.status === "cancelled";
  // Where a merge goes: the branch the folder has now (Gunter's base is a commit id).
  const into = f.target || (/^[0-9a-f]{40,}$/.test(f.base) ? f.base.slice(0, 12) : f.base);
  const run = (p: () => Promise<unknown>) => void act(p).then(onChange);
  return (
    <li className="rounded-[10px] border border-[var(--line)] p-3">
      <div className="flex items-baseline gap-2">
        <b className="min-w-0 flex-1 text-[13px] font-medium">{f.finding.title || f.finding.rule || f.job}</b>
        <span className="t4 shrink-0 text-[11px]">{ago(f.updated)}</span>
      </div>
      <p className="t4 text-[11.5px]">
        {f.project} · {f.finding.severity ?? ""} · {f.branch}
      </p>
      <p className={cn("mt-1 text-[12.5px]", fixNeedsYou(f) && "c-wait")}>
        {FIX_STATUS[f.status] ?? f.status} · <span>{`Attempt ${f.attempt} of ${f.max_attempts}`}</span>
      </p>
      {f.session_name ? <p className="t4 text-[11.5px]">Session: {f.session_name}</p> : null}
      {f.note ? <pre className="what mt-1">{f.note}</pre> : null}
      {f.ready ? (
        <>
          <p className="mt-2 text-[12.5px] font-medium">{f.ready.title}</p>
          <div className="card mt-1 max-h-60 overflow-auto px-3 py-2 text-[12.5px]">
            <Markdown src={f.ready.body} />
          </div>
          <pre className="what mt-1">{f.ready.diffstat}</pre>
        </>
      ) : null}
      {f.help ? (
        <>
          <p className="mt-2 text-[12.5px]">
            Gunter could not fix it after {f.max_attempts} attempts. A person must look.
          </p>
          {(f.help.attempts ?? []).map((a, i) => (
            <pre key={i} className="what mt-1">
              {a}
            </pre>
          ))}
        </>
      ) : null}
      {f.status === "approved" && f.merged_into ? (
        <p className="mt-1 text-[12.5px]">{`Merged into ${f.merged_into}`}</p>
      ) : null}
      {f.pr && /^https:\/\//.test(f.pr) ? (
        <a className="mt-1 block text-[12.5px] underline" href={f.pr} target="_blank" rel="noreferrer noopener">
          Open the pull request
        </a>
      ) : null}
      {diff !== null ? (
        <pre className="what mt-2 max-h-96 overflow-auto font-mono text-[11px]">{diff || "No changes."}</pre>
      ) : null}
      <div className="mt-2 flex flex-wrap gap-2">
        {!readOnly ? (
          <button
            type="button"
            className="btn sm"
            disabled={busy}
            onClick={() =>
              diff !== null
                ? setDiff(null)
                : void act(() => api.gunterFixDiff(f.job).then((d) => setDiff(d.diff + (d.truncated ? "\n…" : ""))))
            }
          >
            {diff !== null ? "Hide the diff" : "Show the diff"}
          </button>
        ) : null}
        {manage && !done ? (
          <>
            {f.status === "waiting" || f.status === "fixing" ? (
              <button
                type="button"
                className="btn sm"
                disabled={busy}
                onClick={() => run(() => api.retestGunterFix(f.job))}
              >
                Test again
              </button>
            ) : null}
            {f.status === "ready" ? (
              <>
                <button type="button" className="btn sm primary" disabled={busy} onClick={() => setConfirm("merge")}>
                  Merge
                </button>
                <button type="button" className="btn sm" disabled={busy} onClick={() => setConfirm("pr")}>
                  Open a pull request
                </button>
              </>
            ) : null}
            <button type="button" className="btn sm ghost" disabled={busy} onClick={() => setConfirm("reject")}>
              Reject
            </button>
          </>
        ) : null}
      </div>
      {confirm === "merge" ? (
        <ConfirmSheet
          title="Merge this fix?"
          body={`Its commits go into ${into} of ${f.project}, in your folder. ${into} must be checked out and clean.`}
          action="Merge"
          onConfirm={() => run(() => api.approveGunterFix(f.job, "merge"))}
          onClose={() => setConfirm(null)}
        />
      ) : confirm === "pr" ? (
        <ConfirmSheet
          title="Push and open a pull request?"
          body={`Brine pushes ${f.branch} to the project's GitHub repository and opens a pull request with Gunter's text.`}
          action="Push and open"
          onConfirm={() => run(() => api.approveGunterFix(f.job, "pr"))}
          onClose={() => setConfirm(null)}
        />
      ) : confirm === "reject" ? (
        <ConfirmSheet
          title="Reject this fix?"
          body="Gunter cancels the job; its session goes to the trash."
          action="Reject"
          danger
          onConfirm={() => run(() => api.rejectGunterFix(f.job, ""))}
          onClose={() => setConfirm(null)}
        />
      ) : null}
    </li>
  );
}

// ---------- Gunter's own data, through the admin routes

/** Loads one of Gunter's admin GETs; reload() asks again. */
function useAdmin<T>(path: string | null, q: Record<string, string> = {}) {
  const [data, setData] = useState<T | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const asked = useRef(0); // only the newest answer counts
  const key = path === null ? null : path + "?" + new URLSearchParams(q).toString();
  const reload = useCallback(() => {
    if (key === null || path === null) return;
    const mine = ++asked.current;
    const last =
      <A,>(f: (a: A) => void) =>
      (a: A) =>
        void (mine === asked.current && f(a));
    setErr(null);
    api
      .gunterAdmin<T>("GET", path, q)
      .then(last(setData))
      .catch(last((e: Error) => setErr(e instanceof ApiError && e.status === 404 ? "" : e.message)));
  }, [key]);
  useEffect(() => {
    setData(null);
    reload();
  }, [reload]);
  return { data, err, reload };
}

interface Tool {
  server: string;
  name: string;
  status: string;
  hash: string;
  findings?: { rule: string; severity: string; where: string; detail: string }[] | null;
  definition?: unknown;
}

interface GStatus {
  servers?:
    { name: string; transport: string; changed: number; held: number; rejected: number; killed: boolean }[] | null;
  kill_switches?: { scope: string; reason: string; since: string }[] | null;
}

function ToolsCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const tools = useAdmin<Tool[]>("tools");
  const status = useAdmin<GStatus>("status");
  const { busy, act } = useAct(onError);
  const readOnly = useReadOnly();
  const [kill, setKill] = useState<string | null>(null);
  const review = (t: Tool, how: "approve" | "reject") =>
    void act(() => api.gunterAdmin("POST", `tools/${t.server}/${t.name}/${how}`, {}, { hash: t.hash, by: "" })).then(
      tools.reload,
    );
  const killed = new Map((status.data?.kill_switches ?? []).map((k) => [k.scope, k]));
  const unkill = (scope: string) =>
    void act(() => api.gunterAdmin("POST", "unkill", {}, scope === "_global" ? {} : { server: scope })).then(
      status.reload,
    );
  const pending = (tools.data ?? []).filter((t) => t.status === "quarantined" || t.status === "changed");
  return (
    <>
      <Card
        title="Kill switch"
        sub="Stops every call at once, for all servers or for one."
        right={
          s.can_manage ? (
            killed.has("_global") ? (
              <button type="button" className="btn sm" disabled={busy} onClick={() => unkill("_global")}>
                Turn calls back on
              </button>
            ) : (
              <button type="button" className="btn sm danger-solid" disabled={busy} onClick={() => setKill("_global")}>
                Stop every call
              </button>
            )
          ) : null
        }
      >
        <ul className="flex flex-col gap-2">
          {(status.data?.servers ?? []).map((x) => (
            <li key={x.name} className="flex items-center gap-2">
              <span className="min-w-0 flex-1 text-[13px]">{x.name}</span>
              <span className="t4 text-[11px]">{`${x.held + x.changed} held · ${x.rejected} rejected`}</span>
              {s.can_manage ? (
                killed.has(x.name) ? (
                  <button type="button" className="btn sm" disabled={busy} onClick={() => unkill(x.name)}>
                    Turn back on
                  </button>
                ) : (
                  <button type="button" className="btn sm ghost" disabled={busy} onClick={() => setKill(x.name)}>
                    Stop
                  </button>
                )
              ) : null}
            </li>
          ))}
        </ul>
        {status.err ? <p className="c-red text-[12px]">{status.err}</p> : null}
      </Card>
      <Card
        title="Tool reviews"
        sub="New or changed tools wait here. Read the definition before you let sessions use one."
      >
        {tools.err ? <p className="c-red text-[12px]">{tools.err}</p> : null}
        {tools.data && pending.length === 0 ? <p className="sub">Nothing to review.</p> : null}
        <ul className="flex flex-col gap-3">
          {pending.map((t) => (
            <li key={t.server + "/" + t.name} className="rounded-[10px] border border-[var(--line)] p-3">
              <p className="text-[13px] font-medium">
                {t.server} · {t.name}
              </p>
              <p className="t4 text-[11.5px]">{t.status === "changed" ? "Changed since you allowed it" : "New"}</p>
              {(t.findings ?? []).map((x, i) => (
                <p key={i} className="c-wait mt-1 text-[12px]">
                  {[x.severity, x.rule, x.detail || x.where].filter(Boolean).join(" · ")}
                </p>
              ))}
              {!readOnly ? (
                <pre className="what mt-2 max-h-72 overflow-auto font-mono text-[11px]">
                  {JSON.stringify(t.definition, null, 2)}
                </pre>
              ) : null}
              {s.can_manage ? (
                <div className="mt-2 flex gap-2">
                  <button type="button" className="btn sm primary" disabled={busy} onClick={() => review(t, "approve")}>
                    Allow
                  </button>
                  <button type="button" className="btn sm" disabled={busy} onClick={() => review(t, "reject")}>
                    Block
                  </button>
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      </Card>
      {kill ? (
        <ConfirmSheet
          title={kill === "_global" ? "Stop every call?" : `Stop every call to ${kill}?`}
          body="Sessions get a denial until you turn calls back on."
          action="Stop"
          danger
          onConfirm={() =>
            void act(() =>
              api.gunterAdmin(
                "POST",
                "kill",
                {},
                kill === "_global" ? { reason: "Brine" } : { server: kill, reason: "Brine" },
              ),
            ).then(status.reload)
          }
          onClose={() => setKill(null)}
        />
      ) : null}
    </>
  );
}

function AuditsCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const on = userProjects(s.projects ?? []).filter((p) => p.mode === "find" || p.mode === "fix");
  const [pid, setPid] = useState(on[0]?.id ?? "");
  const report = useAdmin<AuditReport>(pid ? "audit/report" : null, { project: pid });
  const metrics = useAdmin<Record<string, unknown>>(pid ? "metrics" : null, { project: pid });
  const { busy, act } = useAct(onError);
  if (on.length === 0)
    return (
      <div className="card p-4">
        <p className="sub">Turn Gunter on for a project to audit it.</p>
      </div>
    );
  const r = report.data;
  const name = on.find((p) => p.id === pid)?.name ?? "";
  return (
    <>
      <Card
        title="Audits"
        sub="Gunter reads the project's code and grades it. The code stays on the computer that runs Brine."
        right={
          <select
            className="field h-8 w-auto max-w-[45%]"
            aria-label="Project"
            value={pid}
            disabled={busy}
            onChange={(e) => setPid(e.target.value)}
          >
            {on.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        }
      >
        <div className="flex flex-wrap items-center gap-2">
          {s.can_manage ? (
            <button
              type="button"
              className="btn sm primary"
              disabled={busy}
              onClick={() =>
                void act(() => api.gunterAdmin("POST", "audit", { project: pid })).then(() => {
                  report.reload();
                  metrics.reload();
                })
              }
            >
              {busy ? "Auditing…" : r ? "Audit again" : "Audit now"}
            </button>
          ) : null}
          {r ? (
            <button
              type="button"
              className="btn sm"
              onClick={() => saveText(reportFile(name, r.generated), reportMarkdown({ ...r, name }))}
            >
              <Icon name="arrow-up" size={13} className="rotate-180" /> Download the report
            </button>
          ) : null}
        </div>
        {r && metrics.data ? <Numbers m={metrics.data} /> : null}
        {!r && report.err === "" ? <p className="sub mt-3">No audit yet.</p> : null}
        {report.err ? <p className="c-red mt-3 text-[12px]">{report.err}</p> : null}
      </Card>
      {r ? <ReportView key={pid} r={{ ...r, name }} /> : null}
    </>
  );
}

const METRICS: [string, string][] = [
  ["open", "Open problems"],
  ["fixed", "Fixed"],
  ["false_positives", "False positives"],
];

function Numbers({ m }: { m: Record<string, unknown> }) {
  const mttf =
    typeof m.mean_time_to_fix_seconds === "number" && m.mean_time_to_fix_seconds > 0
      ? m.mean_time_to_fix_seconds
      : null;
  return (
    <dl className="mt-3 flex flex-wrap gap-4">
      {METRICS.map(([k, label]) =>
        typeof m[k] === "number" ? (
          <div key={k}>
            <dt className="t4 text-[11px]">{label}</dt>
            <dd className="text-[15px] font-medium">{String(m[k])}</dd>
          </div>
        ) : null,
      )}
      {mttf !== null ? (
        <div>
          <dt className="t4 text-[11px]">Mean time to fix</dt>
          <dd className="text-[15px] font-medium">{mttf < 3600 ? "< 1 h" : `${Math.round(mttf / 3600)} h`}</dd>
        </div>
      ) : null}
    </dl>
  );
}

interface Vendor {
  slug: string;
  vendor: string;
  domain?: string;
  updated?: string;
}

function VendorsCard({ s, onError }: { s: GunterStatus; onError: OnError }) {
  const vendors = useAdmin<Vendor[]>("vendors");
  const [name, setName] = useState("");
  const [domain, setDomain] = useState("");
  const [open, setOpen] = useState<string | null>(null);
  const report = useAdmin<string>(open ? `vendors/${open}/report` : null);
  const { busy, act } = useAct(onError);
  return (
    <Card title="Vendors" sub="Due diligence on the services your projects use.">
      {vendors.err ? <p className="c-red text-[12px]">{vendors.err}</p> : null}
      <ul className="flex flex-col gap-2">
        {(vendors.data ?? []).map((v) => (
          <li key={v.slug} className="rounded-[10px] border border-[var(--line)] p-3">
            <button
              type="button"
              className="flex w-full items-center gap-2 text-left text-[13px]"
              aria-expanded={open === v.slug}
              onClick={() => setOpen(open === v.slug ? null : v.slug)}
            >
              <span className="min-w-0 flex-1">
                <b className="font-medium">{v.vendor}</b> <span className="t4 font-mono text-[11px]">{v.domain}</span>
              </span>
              <Icon name="chev-d" size={15} />
            </button>
            {open === v.slug ? (
              report.data ? (
                <>
                  <pre className="gunter-code max-h-96">{report.data}</pre>
                  <button
                    type="button"
                    className="btn sm mt-2"
                    onClick={() => saveText(reportFile(v.vendor, v.updated), report.data ?? "")}
                  >
                    <Icon name="arrow-up" size={13} className="rotate-180" /> Download the report
                  </button>
                </>
              ) : (
                <p className="sub mt-2">{report.err === "" ? "No report yet." : (report.err ?? "Loading…")}</p>
              )
            ) : null}
          </li>
        ))}
      </ul>
      {s.can_manage ? (
        <div className="mt-3 flex flex-wrap gap-2">
          <input className="field h-8 w-40" placeholder="Name" value={name} onChange={(e) => setName(e.target.value)} />
          <input
            className="field mono h-8 w-48"
            placeholder="example.com"
            value={domain}
            onChange={(e) => setDomain(e.target.value)}
          />
          <button
            type="button"
            className="btn sm"
            disabled={busy || !name.trim() || !domain.trim()}
            onClick={() =>
              void act(() => api.gunterAdmin("POST", "vendors", {}, { name: name.trim(), domain: domain.trim() })).then(
                () => {
                  setName("");
                  setDomain("");
                  vendors.reload();
                },
              )
            }
          >
            <Icon name="plus" size={13} /> Add vendor
          </button>
        </div>
      ) : null}
    </Card>
  );
}

interface LogLine {
  time: string;
  server: string;
  method?: string;
  tool?: string;
  decision: string;
  reason?: string;
}

function LogCard() {
  const log = useAdmin<LogLine[]>("log", { n: "100" });
  return (
    <Card
      title="Log"
      sub="What Gunter allowed and denied: names and decisions only."
      right={
        <button type="button" className="btn sm ghost" aria-label="Refresh" onClick={log.reload}>
          <Icon name="refresh" size={13} />
        </button>
      }
    >
      {log.err ? <p className="c-red text-[12px]">{log.err}</p> : null}
      <ul className="flex flex-col gap-1">
        {[...(log.data ?? [])].reverse().map((l, i) => (
          <li key={i} className="flex gap-2 font-mono text-[11px]">
            <span className="t4 shrink-0">{ago(l.time)}</span>
            <span className={cn("shrink-0", /deny|block/.test(l.decision) && "c-red")}>{l.decision}</span>
            <span className="trunc">
              {l.server} {l.tool ?? l.method ?? ""} {l.reason ? `· ${l.reason}` : ""}
            </span>
          </li>
        ))}
      </ul>
    </Card>
  );
}
