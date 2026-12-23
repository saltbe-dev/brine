import { cn } from "../brand";
import { useCallback, useEffect, useState } from "react";
import { ACTION_LABEL, useAgentInfo, usePendingApprovals } from "../lib/agent";
import { ACCESS, brineRunning, ruleFor, ruleSummary, stepLimit } from "../lib/agent-rules";
import { api, type AgentInfo, type Approval, type AuditEntry, type Autonomy, type ProjectRule } from "../lib/api";
import { dock } from "../lib/brine-dock";
import { useFeed, useFeedEvent } from "../lib/feed";
import { secondsLeft } from "../lib/gunter";
import { locale } from "../lib/i18n";
import { useReadOnly } from "../lib/me";
import { navigate } from "../lib/router";
import { AGENT_PROJECT, ago, type Project } from "../lib/sessions";
import { Icon, type IconName } from "./icons";
import { Command, RemoteCLIs } from "./remote-cli";
import { Switch } from "./status";

const MODES: { id: Autonomy; title: string; icon: IconName; body: string }[] = [
  {
    id: "ask",
    title: "Ask me",
    icon: "hand",
    body: "Every action that changes something waits for you: starting sessions, typing into them, stopping, publishing.",
  },
  {
    id: "assist",
    title: "Assist",
    icon: "chat",
    body: "Starts sessions and types into them on its own. Stopping, trashing and publishing wait for you.",
  },
  {
    id: "autopilot",
    title: "Autopilot",
    icon: "spark",
    body: "Runs the plan end to end. Only the hard limits below wait for you.",
  },
];

const HARD_LIMITS = [
  "Commands on this computer, outside the sessions",
  "Pushes to a project's default branch (unless you allow it per project below)",
  "Force pushes, deleting GitHub repositories or branches: never done by Brine",
  "Deleting a session for good, reading your tokens and keys: not possible for agents",
];

/** Settings → Brine agent. */
export function AgentPanel({ onError }: { onError: (m: string) => void }) {
  const { info, set } = useAgentInfo();
  const { projects } = useFeed();
  const [busy, setBusy] = useState(false);
  const readOnly = useReadOnly();
  const ask = useAskBrine();

  const setMode = (m: Autonomy) => {
    setBusy(true);
    api
      .setAutonomy(m)
      .then(set)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  const own = projects.filter((p) => p.name !== AGENT_PROJECT);

  return (
    <>
      <section className="glass p-6" aria-label="Ask Brine">
        <div className="tile">
          <Icon name="chat" size={20} />
        </div>
        <h3 className="mt-4 text-[18px] font-medium tracking-tight text-[var(--t1)]">Ask Brine</h3>
        <p className="sub mt-1 max-w-[560px] text-[13px]">
          Brine's own chat. It starts sessions, gives them tasks, watches them and publishes their branches, through
          whichever of Claude Code, Codex, Gemini CLI or Antigravity you connected. It has a shell of its own too.
        </p>
        <div className="mt-4 flex flex-wrap gap-2">
          <button type="button" className="btn primary" disabled={!info?.mcp_enabled} onClick={ask}>
            <Icon name="chat" size={15} /> Open Brine
          </button>
          <button type="button" className="btn" disabled={!info?.mcp_enabled} onClick={() => navigate("/brine/shell")}>
            <Icon name="term" size={15} /> Brine's shell
          </button>
        </div>
        {info && !info.mcp_enabled ? (
          <div className="note mt-4">
            <Icon name="info" size={15} />
            <span>The MCP endpoint is off. Start Brine without --mcp-listen off to use the agent.</span>
          </div>
        ) : null}
      </section>

      <section aria-label="Autonomy">
        <h3 className="h3 mb-2 mt-2">Autonomy</h3>
        <div className="grid gap-2 sm:grid-cols-3" role="radiogroup" aria-label="Autonomy">
          {MODES.map((m) => (
            <button
              key={m.id}
              type="button"
              role="radio"
              aria-checked={info?.mode === m.id}
              disabled={busy || !info}
              className={cn(
                "card mode flex flex-col items-stretch justify-start p-4 text-left",
                info?.mode === m.id && "on",
              )}
              onClick={() => setMode(m.id)}
            >
              <span className="flex items-center gap-2">
                <Icon name={m.icon} size={16} />
                <b className="text-[14px] font-medium text-[var(--t1)]">{m.title}</b>
                {m.id === "assist" ? <span className="t4 ml-auto text-[11px]">default</span> : null}
              </span>
              <span className="sub mt-1.5 block text-[12.5px] leading-snug">{m.body}</span>
            </button>
          ))}
        </div>
        <div className="card mt-2.5 p-4">
          <p className="h3 flex items-center gap-2 text-[13px]">
            <Icon name="shield" size={15} /> Always asks, in every mode
          </p>
          <ul className="sub mt-2 flex flex-col gap-1 text-[12.5px]">
            {HARD_LIMITS.map((l) => (
              <li key={l} className="flex gap-2">
                <span className="t4">·</span>
                {l}
              </li>
            ))}
          </ul>
        </div>
      </section>

      {own.length ? <ProjectRules projects={own} info={info} set={set} onError={onError} /> : null}

      {own.length ? (
        <section aria-label="Default-branch pushes">
          <h3 className="h3 mb-2 mt-2">Pushes to the default branch</h3>
          <ul className="card divide">
            {own.map((p) => (
              <li key={p.id} className="srow">
                <span className="ic">
                  <Icon name="repo" size={16} />
                </span>
                <div className="min-w-0 flex-1">
                  <p className="h3 trunc text-[13.5px]">{p.name}</p>
                  <p className="sub">Allow pushes to the default branch without asking</p>
                </div>
                <Switch
                  label={`Allow pushes to ${p.name}'s default branch without asking`}
                  on={!!info?.default_push[p.id]}
                  disabled={!info}
                  onChange={(v) =>
                    void api
                      .setDefaultPush(p.id, v)
                      .then(set)
                      .catch((e: Error) => onError(e.message))
                  }
                />
              </li>
            ))}
          </ul>
          <p className="sub mt-2">Off by default. Force pushes are never made, whatever this says.</p>
        </section>
      ) : null}

      <section aria-label="Connect your own orchestrator">
        <h3 className="h3 mb-2 mt-2">Your own orchestrator</h3>
        <div className="card p-4">
          <p className="sub text-[12.5px]">
            Let your own Claude Code, Codex or Gemini CLI drive Brine, with the same rules. Run one line, then start the
            CLI again.
          </p>
          <p className="h3 mt-4 text-[13px]">On the computer running Brine</p>
          <Command text="brine mcp add" />
          <p className="sub mt-1.5 text-[12px]">Connects every one of the three that is installed there.</p>
          {info?.mcp_enabled && !readOnly ? <RemoteCLIs onError={onError} /> : null}
        </div>
      </section>

      <AuditLog onError={onError} />
    </>
  );
}

/** Where Brine may start sessions, and how many of its own may run at once. The server enforces it. */
function ProjectRules({
  projects,
  info,
  set,
  onError,
}: {
  projects: Project[];
  info: AgentInfo | null;
  set: (i: AgentInfo) => void;
  onError: (m: string) => void;
}) {
  const { sessions } = useFeed();
  const readOnly = useReadOnly();
  const [busy, setBusy] = useState<string | null>(null);
  const save = (id: string, rule: ProjectRule) => {
    setBusy(id);
    api
      .setProjectRule(id, rule)
      .then(set)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(null));
  };
  return (
    <section aria-label="Allowed projects">
      <h3 className="h3 mb-2 mt-2">Allowed projects</h3>
      <ul className="card divide">
        {projects.map((p) => {
          const rule = ruleFor(info, p.id);
          const off = !info || readOnly || busy === p.id;
          return (
            <li key={p.id} className="srow flex-wrap">
              <span className="ic">
                <Icon name="repo" size={16} />
              </span>
              <div className="min-w-0 flex-1">
                <p className="h3 trunc text-[13.5px]">{p.name}</p>
                <p className="sub">{ruleSummary(rule, brineRunning(sessions, p.id))}</p>
              </div>
              <div className="seg" role="group" aria-label={`May Brine start sessions in ${p.name}`}>
                {ACCESS.map((a) => (
                  <button
                    key={a.id}
                    type="button"
                    title={a.hint}
                    aria-pressed={rule.sessions === a.id}
                    disabled={off}
                    onClick={() => rule.sessions !== a.id && save(p.id, { ...rule, sessions: a.id })}
                  >
                    {a.label}
                  </button>
                ))}
              </div>
              <div
                className="seg items-center"
                role="group"
                aria-label={`Sessions Brine may run at once in ${p.name}`}
                title="Sessions Brine started, running at once. 0 means no limit."
              >
                <button
                  type="button"
                  aria-label="Fewer"
                  disabled={off || rule.sessions === "never" || rule.max_running === 0}
                  onClick={() => save(p.id, { ...rule, max_running: stepLimit(rule.max_running, -1) })}
                >
                  −
                </button>
                <span className="min-w-[64px] cursor-default text-[var(--t1)]">
                  {rule.max_running ? `${rule.max_running} at once` : "No limit"}
                </span>
                <button
                  type="button"
                  aria-label="More"
                  disabled={off || rule.sessions === "never"}
                  onClick={() => save(p.id, { ...rule, max_running: stepLimit(rule.max_running, 1) })}
                >
                  +
                </button>
              </div>
            </li>
          );
        })}
      </ul>
      <p className="sub mt-2">
        Where Brine may start sessions on its own, and how many of its own may run at once. Applies to any orchestrator
        you connect. Sessions you start are not counted.
      </p>
    </section>
  );
}

function AuditLog({ onError }: { onError: (m: string) => void }) {
  const [list, setList] = useState<AuditEntry[] | null>(null);
  const [more, setMore] = useState(true);
  const load = useCallback(() => {
    api
      .audit()
      .then((l) => {
        setList(l);
        setMore(l.length === 100);
      })
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(load, [load]);
  useFeedEvent(
    "audit.added",
    useCallback((d: unknown) => setList((l) => (l ? [d as AuditEntry, ...l] : l)), []),
  );
  const older = () => {
    const last = list?.[list.length - 1];
    if (!last) return;
    api
      .audit(last.id)
      .then((l) => {
        setList((cur) => [...(cur ?? []), ...l]);
        setMore(l.length === 100);
      })
      .catch((e: Error) => onError(e.message));
  };
  return (
    <section aria-label="Audit log">
      <h3 className="h3 mb-2 mt-2">Audit log</h3>
      <ul className="card divide audit">
        {list?.map((e) => (
          <li key={e.id} className="px-4 py-2.5">
            <div className="flex items-baseline gap-2">
              <b className="text-[13px] font-medium text-[var(--t1)]">{ACTION_LABEL[e.action] ?? e.action}</b>
              <span className="trunc font-mono text-[11.5px] text-[var(--t2)]">{e.target}</span>
              <span className="t4 ml-auto shrink-0 text-[11px]" title={new Date(e.at).toLocaleString(locale)}>
                {ago(e.at)}
              </span>
            </div>
            <p className="sub mt-0.5 text-[12px]">
              {e.actor} ·{" "}
              <span
                className={cn(
                  /fail|refused|denied/.test(e.outcome) && "c-red",
                  /requested/.test(e.outcome) && "c-wait",
                )}
              >
                {e.outcome}
              </span>
            </p>
          </li>
        ))}
        {list && list.length === 0 ? <li className="sub px-4 py-4">Nothing yet.</li> : null}
      </ul>
      {more && list?.length ? (
        <button type="button" className="btn sm mt-2" onClick={older}>
          Older
        </button>
      ) : null}
    </section>
  );
}

/** Opens Ask Brine on the right of the current screen. */
export function useAskBrine(): () => void {
  return useCallback(() => dock.open({ tab: "chat" }), []);
}

/**
 * What an outside request (Gunter's held call) carries: its text, which came
 * from an MCP server or a session, as plain text only, and the time left
 * before it is denied on its own.
 */
function Outside({ a }: { a: Approval }) {
  const [now, setNow] = useState(() => Date.now());
  const dl = a.expires_at;
  useEffect(() => {
    if (!dl) return;
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [dl]);
  if (!a.untrusted && !dl) return null;
  const left = dl ? secondsLeft(dl, now) : 0;
  return (
    <>
      {a.untrusted ? (
        <>
          <p className="t4 mt-1.5 text-[11px]">From the server, not checked by Brine:</p>
          <pre className="what untrusted">{a.untrusted}</pre>
        </>
      ) : null}
      {dl ? (
        <p className={cn("mt-1 text-[11px]", left < 30 ? "c-red" : "t4")} role="timer">
          {left > 0
            ? `Denied on its own in ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}`
            : "Denied: no answer in time"}
        </p>
      ) : null}
    </>
  );
}

/** Pending approvals, docked over every page. */
export function ApprovalDock({ onError }: { onError: (m: string) => void }) {
  const { list, reload } = usePendingApprovals();
  const readOnly = useReadOnly();
  const [open, setOpen] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const n = list.length;
  useEffect(() => {
    if (n > 0) setOpen(true);
  }, [n]);
  if (n === 0) return null;
  const decide = (a: Approval, approve: boolean) => {
    setBusy(a.id);
    api
      .decide(a.id, approve)
      .catch((e: Error) => onError(e.message))
      .finally(() => {
        setBusy(null);
        reload();
      });
  };
  return (
    <aside className="approvals pb-safe" aria-label="Waiting for your approval" aria-live="polite">
      <button type="button" className="head" onClick={() => setOpen((o) => !o)} aria-expanded={open}>
        <i className="pulse" />
        <b>{n} waiting for you</b>
        <Icon name={open ? "chev-d" : "chev-r"} size={14} className="ml-auto" />
      </button>
      {open ? (
        <ul>
          {list.map((a) => (
            <li key={a.id}>
              <p className="flex items-baseline gap-2">
                <b className="text-[13px] font-medium text-[var(--t1)]">{ACTION_LABEL[a.action] ?? a.action}</b>
                <span className="t4 ml-auto shrink-0 text-[11px]">{ago(a.created_at)}</span>
              </p>
              <pre className={cn("what", a.action === "host_exec" && "danger")}>{a.summary}</pre>
              <Outside a={a} />
              <p className="t4 mt-1 text-[11px]">Asked by {a.actor}</p>
              {readOnly ? (
                <p className="t4 mt-2 text-[11px]">Approve or deny it from a full device.</p>
              ) : (
                <div className="mt-2.5 flex gap-2">
                  <button
                    type="button"
                    className="btn sm primary flex-1"
                    disabled={busy === a.id}
                    onClick={() => decide(a, true)}
                  >
                    <Icon name="check" size={13} /> Approve
                  </button>
                  <button
                    type="button"
                    className="btn sm flex-1"
                    disabled={busy === a.id}
                    onClick={() => decide(a, false)}
                  >
                    Deny
                  </button>
                </div>
              )}
            </li>
          ))}
        </ul>
      ) : null}
    </aside>
  );
}

/** Ask me / Assist / Autopilot, for page headers. Each choice is audited by the server. */
export function ModeSwitch({ onError }: { onError: (m: string) => void }) {
  const { info, set } = useAgentInfo();
  const readOnly = useReadOnly();
  const [busy, setBusy] = useState(false);
  const pick = (m: Autonomy) => {
    if (!info || info.mode === m) return;
    setBusy(true);
    api
      .setAutonomy(m)
      .then(set)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  return (
    <div className="seg" role="group" aria-label="What Brine may do on its own">
      {MODES.map((m) => (
        <button
          key={m.id}
          type="button"
          aria-pressed={info?.mode === m.id}
          disabled={busy || readOnly || !info}
          title={m.body}
          onClick={() => pick(m.id)}
        >
          {m.title}
        </button>
      ))}
    </div>
  );
}

/** Pending approvals as cards inside an Ask Brine conversation. */
export function InlineApprovals({ onError }: { onError: (m: string) => void }) {
  const { list, reload } = usePendingApprovals();
  const readOnly = useReadOnly();
  const [busy, setBusy] = useState<string | null>(null);
  if (list.length === 0) return null;
  const decide = (a: Approval, approve: boolean) => {
    setBusy(a.id);
    api
      .decide(a.id, approve)
      .catch((e: Error) => onError(e.message))
      .finally(() => {
        setBusy(null);
        reload();
      });
  };
  return (
    <div className="flex flex-col gap-3" aria-live="polite">
      {list.map((a) => (
        <div key={a.id} className="approve" role="group" aria-label="Approval needed">
          <div className="hd">
            <Icon name={a.action === "host_exec" ? "warn" : "hand"} size={15} className="c-wait" />
            <b className="text-[13px] font-medium text-[var(--t1)]">{ACTION_LABEL[a.action] ?? a.action}</b>
            <span className="chip waiting ml-auto">Needs you</span>
          </div>
          <pre className="cmd">{a.summary}</pre>
          <Outside a={a} />
          <div className="ft">
            {readOnly ? (
              <span className="t4 text-[11.5px]">Approve or deny it from a full device.</span>
            ) : (
              <>
                <button
                  type="button"
                  className="btn sm primary"
                  disabled={busy === a.id}
                  onClick={() => decide(a, true)}
                >
                  <Icon name="check" size={13} /> Approve
                </button>
                <button type="button" className="btn sm" disabled={busy === a.id} onClick={() => decide(a, false)}>
                  Deny
                </button>
              </>
            )}
            <span className="t4 ml-auto text-[11px]">
              {a.actor} · {ago(a.created_at)}
            </span>
          </div>
        </div>
      ))}
    </div>
  );
}
