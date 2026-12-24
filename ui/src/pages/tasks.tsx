import { useEffect, useState, type FormEvent } from "react";
import { api } from "../lib/api";
import { useFeed } from "../lib/feed";
import { useReadOnly } from "../lib/me";
import { navigate, type Route } from "../lib/router";
import { CLI_LABEL, plural, type Project } from "../lib/sessions";
import {
  applyTask,
  duration,
  groupTasks,
  isNotGitHubError,
  STATUS_LABEL,
  taskErrorText,
  taskStore,
  useTasks,
  type Diff,
  type Task,
} from "../lib/tasks";
import { ConfirmSheet } from "../components/dialogs";
import { Icon } from "../components/icons";
import { Markdown } from "../components/markdown";
import { NewTaskSheet } from "../components/new-task";
import { Field, Sheet } from "../components/sheet";
import { AppShell, PageTitle } from "../components/shell";
import { DiffFileView, GROUPS, ReviewActions, TaskChip, TaskInbox } from "../components/task-parts";

type OnError = (m: string) => void;

/** The project's name: from the live feed, else what the API said. */
function projectName(t: Task, projects: readonly Project[]): string {
  return projects.find((p) => p.id === t.project_id)?.name ?? t.project ?? "";
}

/** The project's and session's names, live. */
function useNames(t: Task): { project: string; session: string } {
  const { projects, sessions } = useFeed();
  return { project: projectName(t, projects), session: sessions.get(t.session_id)?.name ?? t.session ?? "" };
}

export function TasksPage({ route, onError }: { route: Route; onError: OnError }) {
  const { tasks, loaded, unavailable } = useTasks();
  const { projects } = useFeed();
  const readOnly = useReadOnly();
  const [creating, setCreating] = useState(false);
  const now = Date.now();
  const groups = groupTasks(tasks, now);
  const shown = GROUPS.reduce((n, g) => n + groups[g.key].length, 0);
  const waiting = groups.needs.length + groups.review.length;

  return (
    <AppShell
      route={route}
      onError={onError}
      title={<PageTitle sub={loaded ? `${plural(waiting, "task")} waiting on you` : undefined}>Tasks</PageTitle>}
      actions={
        readOnly || unavailable ? null : (
          <button type="button" className="btn primary" onClick={() => setCreating(true)}>
            <Icon name="plus" size={14} /> <span className="hidden sm:inline">New task</span>
            <span className="sm:hidden">New</span>
          </button>
        )
      }
    >
      <div className="mx-auto max-w-3xl">
        {!loaded ? (
          <div className="card h-40 animate-pulse opacity-60" />
        ) : unavailable ? (
          <p className="sub mt-10 text-center">This Brine does not run tasks yet. Update it in Settings → Updates.</p>
        ) : shown === 0 ? (
          <section className="mt-16 text-center">
            <div className="tile mx-auto">
              <Icon name="check" size={20} />
            </div>
            <h2 className="h2 mt-4">No tasks yet</h2>
            <p className="sub mx-auto mt-1 max-w-sm">
              Write what you want and leave. It runs on its own in a fresh session and comes back here for review.
            </p>
            {readOnly ? null : (
              <button type="button" className="btn primary mt-5" onClick={() => setCreating(true)}>
                <Icon name="plus" size={14} /> New task
              </button>
            )}
          </section>
        ) : (
          <TaskInbox groups={groups} now={now} projectName={(t) => projectName(t, projects)} />
        )}
      </div>
      {creating ? <NewTaskSheet onClose={() => setCreating(false)} onError={onError} /> : null}
    </AppShell>
  );
}

// ---------- review ----------

function ChangesSheet({ onSend, onClose }: { onSend: (text: string) => Promise<void>; onClose: () => void }) {
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!text.trim()) return;
    setBusy(true);
    setError(null);
    onSend(text)
      .then(onClose)
      .catch((err: Error) => {
        setError(err.message);
        setBusy(false);
      });
  };
  return (
    <Sheet title="Ask for changes" onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="What should change?" hint="Sent to the same session; the task comes back for review when done.">
          <textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={6}
            maxLength={32768}
            required
            autoCapitalize="sentences"
            className="w-full"
            disabled={busy}
          />
        </Field>
        {error ? (
          <div className="note c-red" role="alert">
            <Icon name="info" size={15} />
            <span>{error}</span>
          </div>
        ) : null}
        <div className="flex justify-end gap-2">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !text.trim()}>
            {busy ? "Sending…" : "Send"}
          </button>
        </div>
      </form>
    </Sheet>
  );
}

/** Whether the diff can be read now: the session runs only while the task is open. */
function diffReadable(t: Task): boolean {
  return t.session_id !== "" && t.status !== "queued" && t.status !== "approved" && t.status !== "discarded";
}

function DiffSection({ t }: { t: Task }) {
  const [diff, setDiff] = useState<Diff | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [open, setOpen] = useState<Set<string>>(new Set());
  const readable = diffReadable(t);
  // A new review (after "Ask for changes") has a new diff.
  const key = `${t.id}|${t.status}|${t.finished_at ?? ""}`;
  useEffect(() => {
    if (!readable) return;
    let live = true;
    setError(null);
    api
      .taskDiff(t.id)
      .then((d) => live && setDiff(d))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [key, readable, t.id]);

  if (!readable)
    return (
      <p className="sub">
        {t.status === "queued"
          ? "The task has not started yet."
          : "The session is no longer running; open it from the session list to look at the work."}
      </p>
    );
  if (error) return <p className="sub c-red">{error}</p>;
  if (!diff) return <div className="card h-24 animate-pulse opacity-60" />;
  if (!diff.files.length) return <p className="sub">No changes yet.</p>;
  const toggle = (p: string) =>
    setOpen((cur) => {
      const next = new Set(cur);
      if (next.has(p)) next.delete(p);
      else next.add(p);
      return next;
    });
  const added = diff.files.reduce((n, f) => n + f.added, 0);
  const removed = diff.files.reduce((n, f) => n + f.removed, 0);
  return (
    <>
      <p className="sub mb-2">
        {plural(diff.total, "file")} changed · <span className="c-green">+{added}</span>{" "}
        <span className="c-red">−{removed}</span>
        {diff.truncated ? ` · the first ${diff.files.length} are shown` : ""}
      </p>
      <ul className="card divide overflow-hidden">
        {diff.files.map((f) => (
          <DiffFileView key={f.path} f={f} open={open.has(f.path)} onToggle={() => toggle(f.path)} />
        ))}
      </ul>
    </>
  );
}

export function ReviewPage({ route, id, onError }: { route: Route; id: string; onError: OnError }) {
  const { tasks, pushDefault, loaded } = useTasks();
  const readOnly = useReadOnly();
  const [fetched, setFetched] = useState<Task | null>(null);
  const [missing, setMissing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [dialog, setDialog] = useState<"changes" | "discard" | "merge" | null>(null);
  const listed = tasks.find((t) => t.id === id);
  // Old tasks are not in the list: ask for this one.
  useEffect(() => {
    if (!loaded || listed) return;
    api.task(id).then(setFetched, () => setMissing(true));
  }, [id, loaded, listed]);
  const t = listed ?? fetched;

  const run = (p: Promise<Task>) => {
    setBusy(true);
    return p
      .then((nt) => taskStore.set({ tasks: applyTask(taskStore.getSnapshot().tasks, nt) }))
      .finally(() => setBusy(false));
  };

  return (
    <AppShell
      route={route}
      onError={onError}
      title={
        <div className="flex min-w-0 items-center gap-2">
          <button
            type="button"
            className="icon-btn -ml-1"
            aria-label="Back to tasks"
            onClick={() => navigate("/tasks")}
          >
            <Icon name="back" size={16} />
          </button>
          <PageTitle sub={t ? STATUS_LABEL[t.status] : undefined}>{t?.title ?? "Task"}</PageTitle>
        </div>
      }
    >
      <div className="mx-auto max-w-3xl pb-32 lg:pb-28">
        {missing ? (
          <p className="sub mt-10 text-center">This task does not exist any more.</p>
        ) : !t ? (
          <div className="card h-40 animate-pulse opacity-60" />
        ) : (
          <ReviewBody t={t} />
        )}
      </div>
      {t && !readOnly ? (
        <ReviewActions
          status={t.status}
          busy={busy}
          pushDefault={!!t.to_default || !!pushDefault[t.project_id]}
          release={t.release}
          local={t.publish === "local"}
          onApprove={() =>
            t.publish === "local"
              ? setDialog("merge")
              : void run(api.approveTask(t.id)).catch((e: Error) => {
                  // The review shows this one in its own banner.
                  if (!isNotGitHubError(e.message)) onError(e.message);
                })
          }
          onChanges={() => setDialog("changes")}
          onDiscard={() => setDialog("discard")}
        />
      ) : null}
      {t && dialog === "merge" ? (
        <ConfirmSheet
          title="Merge into the project's folder?"
          body="This project is not on GitHub. The task's branch is merged into the branch checked out in the project's folder, with a merge commit. The folder must have no uncommitted changes. Nothing is pushed."
          action="Merge"
          onConfirm={() => void run(api.approveTask(t.id, "merge")).catch((e: Error) => onError(e.message))}
          onClose={() => setDialog(null)}
        />
      ) : t && dialog === "changes" ? (
        <ChangesSheet onSend={(text) => run(api.askTaskChanges(t.id, text))} onClose={() => setDialog(null)} />
      ) : t && dialog === "discard" ? (
        <ConfirmSheet
          title="Discard this task?"
          body="Its session goes to the trash, where you can still restore it. Nothing is pushed."
          action="Discard"
          danger
          onConfirm={() => void run(api.discardTask(t.id)).catch((e: Error) => onError(e.message))}
          onClose={() => setDialog(null)}
        />
      ) : null}
    </AppShell>
  );
}

function ReviewBody({ t }: { t: Task }) {
  const { project, session } = useNames(t);
  const took = duration(t);
  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center gap-2">
        <TaskChip status={t.status} />
        <span className="sub">
          {project ? `${project} · ` : ""}
          {CLI_LABEL[t.cli]}
          {took ? ` · ${took}` : ""}
        </span>
        {session ? (
          <button
            type="button"
            className="link ml-auto text-[12.5px]"
            onClick={() => navigate(`/s/${encodeURIComponent(session)}`)}
          >
            Open the session
          </button>
        ) : null}
      </div>
      {t.error ? (
        <div className="note bad" role="status">
          <Icon name="warn" size={15} />
          <span>
            {t.error === "timed out" ? "It ran past its time limit and is waiting for you." : taskErrorText(t.error)}
          </span>
        </div>
      ) : null}
      {t.pr_url ? (
        <a className="note" href={t.pr_url} target="_blank" rel="noreferrer noopener">
          <Icon name="ext" size={15} />
          <span className="trunc">Pull request: {t.pr_url}</span>
        </a>
      ) : t.status === "approved" && t.publish === "local" ? (
        <div className="note">
          <Icon name="check" size={15} />
          <span>Merged into the project's folder.</span>
        </div>
      ) : t.status === "approved" ? (
        <div className="note">
          <Icon name="check" size={15} />
          <span>Pushed to the default branch{t.release ? ` and tagged ${t.release}` : ""}.</span>
        </div>
      ) : null}
      {t.branches?.length ? <p className="sub">Merges {t.branches.join(", ")}</p> : null}
      <section aria-label="Summary">
        <h2 className="label mb-2">Summary</h2>
        {t.summary ? (
          // Written by the CLI: read as Markdown into React elements, never as HTML.
          <div className="card px-4 py-3">
            <Markdown src={t.summary} />
          </div>
        ) : (
          <p className="sub">{t.status === "review" ? "The CLI left no summary." : "Not written yet."}</p>
        )}
      </section>
      <section aria-label="Files">
        <h2 className="label mb-2">Files</h2>
        <DiffSection t={t} />
      </section>
      <details className="card px-4 py-3">
        <summary className="sub cursor-pointer">The prompt</summary>
        <p className="mt-2 text-[13px] whitespace-pre-wrap text-[var(--t2)]">{t.prompt}</p>
      </details>
    </div>
  );
}
