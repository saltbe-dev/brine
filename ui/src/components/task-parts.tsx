// The parts of the Tasks pages that only render what they are given (no live
// state), so they can be tested on their own.
import { cn } from "../brand";
import { navigate } from "../lib/router";
import { t } from "../lib/i18n";
import { ago, CLI_LABEL } from "../lib/sessions";
import {
  actionsFor,
  duration,
  lineKind,
  STATUS_CHIP,
  STATUS_LABEL,
  type DiffFile,
  type Task,
  type TaskGroups,
  type TaskStatus,
} from "../lib/tasks";
import { Icon } from "./icons";

export function TaskChip({ status, sm }: { status: TaskStatus; sm?: boolean }) {
  return (
    <span className={cn("chip", STATUS_CHIP[status], sm && "sm")}>
      {status === "running" || status === "queued" ? (
        <i className="dot" />
      ) : status === "needs_you" || status === "failed" ? (
        <Icon name="warn" size={11} stroke={2.4} />
      ) : status === "discarded" ? (
        <Icon name="x" size={10} stroke={2.4} />
      ) : (
        <Icon name="check" size={11} stroke={2.6} />
      )}
      {STATUS_LABEL[status]}
    </span>
  );
}

function TaskRow({ t, now, project }: { t: Task; now: number; project: string }) {
  const when =
    t.status === "queued"
      ? `queued ${ago(t.created_at, now)}`
      : t.status === "running"
        ? `running for ${duration(t, now)}`
        : ago(t.finished_at ?? t.updated_at, now);
  return (
    <li>
      <button
        type="button"
        className="flex w-full items-center gap-3 px-4 py-3 text-left hover:bg-[rgb(var(--ink)/0.03)]"
        onClick={() => navigate(`/tasks/${encodeURIComponent(t.id)}`)}
      >
        <div className="min-w-0 flex-1">
          <p className="trunc text-[13.5px] font-medium text-[var(--t1)]">{t.title}</p>
          <p className="sub trunc">
            {project ? `${project} · ` : ""}
            {CLI_LABEL[t.cli]} · {when}
          </p>
          {t.error && (t.status === "needs_you" || t.status === "failed") ? (
            <p className="sub trunc c-red">{t.error}</p>
          ) : null}
        </div>
        <TaskChip status={t.status} sm />
      </button>
    </li>
  );
}

export const GROUPS: { key: keyof TaskGroups; title: string }[] = [
  { key: "needs", title: "Needs you" },
  { key: "review", title: "Ready for review" },
  { key: "active", title: "Running and queued" },
  { key: "done", title: "Done (last 7 days)" },
];

/** The four groups of the inbox; empty groups are left out. */
export function TaskInbox({
  groups,
  now,
  projectName,
}: {
  groups: TaskGroups;
  now: number;
  projectName: (t: Task) => string;
}) {
  return (
    <div className="space-y-6">
      {GROUPS.map(({ key, title }) =>
        groups[key].length ? (
          <section key={key} aria-label={title}>
            <h2 className="label mb-2 flex items-center gap-2">
              {title} <span className="count">{groups[key].length}</span>
            </h2>
            <ul className="card divide">
              {groups[key].map((t) => (
                <TaskRow key={t.id} t={t} now={now} project={projectName(t)} />
              ))}
            </ul>
          </section>
        ) : null,
      )}
    </div>
  );
}

const FILE_STATUS: Record<DiffFile["status"], string> = {
  added: t("new"),
  deleted: t("deleted"),
  modified: "",
  renamed: t("renamed"),
  copied: t("copied"),
  changed: t("mode"),
};

/** One changed file: collapsed to its name and counts, expanding to its diff. */
export function DiffFileView({ f, open, onToggle }: { f: DiffFile; open: boolean; onToggle: () => void }) {
  const tag = FILE_STATUS[f.status];
  return (
    <li className="diff-file">
      <button type="button" className="diff-head" aria-expanded={open} onClick={onToggle}>
        <Icon name="chevron" size={12} className={cn("shrink-0 transition-transform", open && "rotate-90")} />
        <span className="trunc mono min-w-0 flex-1 text-left text-[12px]" title={f.path}>
          {f.old_path ? `${f.old_path} → ` : ""}
          {f.path}
        </span>
        {tag ? <span className="tag">{tag}</span> : null}
        {f.binary ? (
          <span className="mono text-[11px] text-[var(--t3)]">binary</span>
        ) : (
          <span className="mono shrink-0 text-[11px]">
            <span className="c-green">+{f.added}</span> <span className="c-red">−{f.removed}</span>
          </span>
        )}
      </button>
      {open ? (
        f.binary ? (
          <p className="sub px-3 py-2">A binary file: it is listed, not shown.</p>
        ) : f.too_large ? (
          <p className="sub px-3 py-2">Too large to show here: open the session to look at it.</p>
        ) : !f.hunks?.length ? (
          <p className="sub px-3 py-2">No text changes (a mode change or an empty file).</p>
        ) : (
          <div className="diff-body">
            {f.hunks.map((h, i) => (
              <div key={i}>
                <div className="diff-line hunk">{h.header}</div>
                {h.lines.map((l, j) => (
                  <div key={j} className={cn("diff-line", lineKind(l))}>
                    {l || " "}
                  </div>
                ))}
              </div>
            ))}
          </div>
        )
      ) : null}
    </li>
  );
}

/** The three buttons, fixed at the bottom on a phone. Disabled where the status does not allow them. */
export function ReviewActions({
  status,
  busy,
  pushDefault,
  release,
  local,
  onApprove,
  onChanges,
  onDiscard,
}: {
  status: TaskStatus;
  busy: boolean;
  pushDefault: boolean;
  /** The tag Approve creates, if any. */
  release?: string;
  /** The project is not on GitHub: Approve merges the branch in the project's folder. */
  local?: boolean;
  onApprove: () => void;
  onChanges: () => void;
  onDiscard: () => void;
}) {
  const can = actionsFor(status);
  return (
    <div className="review-bar pb-safe">
      <div className="mx-auto flex max-w-3xl items-center gap-2">
        <button
          type="button"
          className="btn primary flex-1"
          disabled={busy || !can.approve}
          title={
            local
              ? "Merges the branch into the branch checked out in the project's folder"
              : pushDefault
                ? "Pushes straight to the default branch"
                : "Pushes the branch and opens a pull request"
          }
          onClick={onApprove}
        >
          <Icon name="check" size={14} />{" "}
          {busy ? "Working…" : local ? "Merge here" : release ? `Approve and release ${release}` : "Approve"}
        </button>
        <button type="button" className="btn flex-1" disabled={busy || !can.changes} onClick={onChanges}>
          Ask for changes
        </button>
        <button type="button" className="btn danger" disabled={busy || !can.discard} onClick={onDiscard}>
          Discard
        </button>
      </div>
      {can.approve ? (
        <p className="sub mx-auto mt-1.5 max-w-3xl text-center text-[11px]">
          {local
            ? "This project has no GitHub remote: approving merges the branch into the project's checked-out branch."
            : release
              ? `Approve pushes straight to the default branch and creates the tag ${release}.`
              : pushDefault
                ? "Approve pushes straight to the default branch."
                : "Approve opens a pull request."}
        </p>
      ) : null}
    </div>
  );
}
