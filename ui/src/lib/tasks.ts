// Tasks: a prompt that runs unattended in its own session and comes back for
// review. A snapshot from GET /api/v1/tasks, kept current by "task.changed".
import { useEffect, useSyncExternalStore } from "react";
import { api } from "./api";
import { feed, useFeed } from "./feed";
import type { CLI } from "./sessions";

export type TaskStatus = "queued" | "running" | "needs_you" | "review" | "approved" | "discarded" | "failed";

export interface Task {
  id: string;
  project_id: string;
  title: string;
  prompt: string;
  cli: CLI;
  status: TaskStatus;
  session_id: string;
  timeout_min: number;
  pr_url: string;
  summary: string;
  error: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
  updated_at: string;
  /** Work this task merges: sessions, or branches on GitHub. */
  branches?: string[];
  /** Approve pushes straight to the default branch. */
  to_default?: boolean;
  /** The tag Approve creates with that push. */
  release?: string;
  /** Where Approve sends the work: GitHub, or (no GitHub origin) a merge in the project's folder. REST API only. */
  publish?: "github" | "local";
  /** Names, from the REST API (events leave them out). */
  project?: string;
  session?: string;
}

/** One block of a unified diff; each line keeps its +, -, space or \ prefix. */
export interface Hunk {
  header: string;
  lines: string[];
}

export interface DiffFile {
  path: string;
  old_path?: string;
  status: "added" | "deleted" | "modified" | "renamed" | "copied" | "changed";
  added: number;
  removed: number;
  binary?: boolean;
  too_large?: boolean;
  hunks?: Hunk[];
}

export interface Diff {
  base: string;
  files: DiffFile[];
  total: number;
  truncated: boolean;
}

export interface NewTask {
  project: string;
  prompt: string;
  cli?: CLI;
  timeout_min?: number;
}

/** Statuses that are an end: nothing runs any more. */
export const FINAL: readonly TaskStatus[] = ["approved", "discarded", "failed"];

export const STATUS_LABEL: Record<TaskStatus, string> = {
  queued: "Queued",
  running: "Running",
  needs_you: "Needs you",
  review: "Ready for review",
  approved: "Approved",
  discarded: "Discarded",
  failed: "Failed",
};

/** The status chip's look (the session chips' classes). */
export const STATUS_CHIP: Record<TaskStatus, string> = {
  queued: "starting",
  running: "working",
  needs_you: "waiting",
  review: "done",
  approved: "done",
  discarded: "stopped",
  failed: "error",
};

export interface TaskGroups {
  needs: Task[];
  review: Task[];
  active: Task[];
  done: Task[];
}

const WEEK_MS = 7 * 86_400_000;

/**
 * The inbox: Needs you, Ready for review, Running and queued (running first,
 * then the queue in order), Done in the last 7 days (newest first).
 */
export function groupTasks(tasks: readonly Task[], now = Date.now()): TaskGroups {
  const g: TaskGroups = { needs: [], review: [], active: [], done: [] };
  const oldest = (a: Task, b: Task) => a.created_at.localeCompare(b.created_at);
  for (const t of tasks) {
    if (t.status === "needs_you") g.needs.push(t);
    else if (t.status === "review") g.review.push(t);
    else if (t.status === "running" || t.status === "queued") g.active.push(t);
    else if (now - Date.parse(t.finished_at ?? t.updated_at) <= WEEK_MS) g.done.push(t);
  }
  g.needs.sort(oldest);
  g.review.sort(oldest);
  g.active.sort((a, b) => Number(b.status === "running") - Number(a.status === "running") || oldest(a, b));
  g.done.sort((a, b) => (b.finished_at ?? b.updated_at).localeCompare(a.finished_at ?? a.updated_at));
  return g;
}

/** How many tasks wait on the user (the sidebar badge). */
export function waitingOnYou(tasks: readonly Task[]): number {
  return tasks.filter((t) => t.status === "needs_you" || t.status === "review").length;
}

/** Which of the review screen's three buttons work for a status. */
export function actionsFor(status: TaskStatus): { approve: boolean; changes: boolean; discard: boolean } {
  return {
    approve: status === "review",
    changes: status === "review" || status === "needs_you",
    discard: !FINAL.includes(status) || status === "failed",
  };
}

/** "12 min", "1 h 5 min", "40 s": how long the last run took (or has taken). */
export function duration(t: Pick<Task, "started_at" | "finished_at">, now = Date.now()): string {
  if (!t.started_at) return "";
  const end = t.finished_at ? Date.parse(t.finished_at) : now;
  const s = Math.max(0, Math.round((end - Date.parse(t.started_at)) / 1000));
  if (s < 60) return `${s} s`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m} min`;
  return `${Math.floor(m / 60)} h${m % 60 ? ` ${m % 60} min` : ""}`;
}

/** How a diff line is coloured. */
export function lineKind(line: string): "add" | "del" | "note" | "ctx" {
  switch (line[0]) {
    case "+":
      return "add";
    case "-":
      return "del";
    case "\\":
      return "note";
    default:
      return "ctx";
  }
}

/** Upserts a task from an event, keeping the names the event leaves out. */
export function applyTask(list: readonly Task[], t: Task): Task[] {
  const prev = list.find((x) => x.id === t.id);
  const merged = { ...prev, ...t, project: prev?.project ?? t.project, session: t.session ?? prev?.session };
  return prev ? list.map((x) => (x.id === t.id ? merged : x)) : [...list, merged];
}

export interface TaskState {
  tasks: Task[];
  /** Projects whose tasks push straight to the default branch. */
  pushDefault: Record<string, boolean>;
  loaded: boolean;
  /** The server has no task scheduler (an older daemon). */
  unavailable: boolean;
}

class TaskStore {
  private state: TaskState = { tasks: [], pushDefault: {}, loaded: false, unavailable: false };
  private readonly listeners = new Set<() => void>();
  private started = false;

  subscribe = (l: () => void): (() => void) => {
    this.listeners.add(l);
    if (!this.started) {
      this.started = true;
      feed.on("task.changed", (d) => this.set({ tasks: applyTask(this.state.tasks, d as Task) }));
      void this.load();
    }
    return () => this.listeners.delete(l);
  };

  getSnapshot = (): TaskState => this.state;

  set(patch: Partial<TaskState>): void {
    this.state = { ...this.state, ...patch };
    for (const l of this.listeners) l();
  }

  async load(): Promise<void> {
    try {
      const r = await api.tasks();
      this.set({ tasks: r.tasks, pushDefault: r.push_default, loaded: true, unavailable: false });
    } catch {
      this.set({ loaded: true, unavailable: true });
    }
  }
}

export const taskStore = new TaskStore();

/** The tasks, live. Reloads when the event feed reconnects (events may have been missed). */
export function useTasks(): TaskState {
  const s = useSyncExternalStore(taskStore.subscribe, taskStore.getSnapshot);
  const { connected } = useFeed();
  useEffect(() => {
    if (connected) void taskStore.load();
  }, [connected]);
  return s;
}

/** Brine's answer when the project's origin is not on GitHub, so no pull request can be opened. */
export function isNotGitHubError(msg: string): boolean {
  return /origin is not on github|has no "origin" remote/i.test(msg);
}

/** A task's error as the person should read it: the known ones in plain words. */
export function taskErrorText(msg: string): string {
  if (isNotGitHubError(msg))
    return "This project's origin is not on GitHub, so Brine cannot open a pull request. Merge the task into the project's folder instead.";
  return msg;
}
