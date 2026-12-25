// Session state as the UI sees it, and how events change it.
import { singular, t } from "./i18n";

export type SessionStatus = "creating" | "running" | "paused" | "stopped" | "error" | "deleted" | "trashed";
/** "local" is Claude Code with a local model (local AI, beta). */
export type CLI = "claude" | "codex" | "gemini" | "antigravity" | "local" | "shell";

export interface Stats {
  CPUPercent: number;
  MemBytes: number;
  MemLimit: number;
}

export interface Session {
  id: string;
  project_id: string;
  project: string;
  name: string;
  cli: CLI;
  /** The local model a "local" session runs. */
  model?: string;
  status: SessionStatus;
  branch: string;
  created_by: "user" | "orchestrator" | "task" | "gunter";
  error?: string;
  folder_id?: string;
  trashed_at?: string;
  created_at: string;
  updated_at: string;
  container_state?: string;
  stats?: Stats | null;
  /** What the CLI is doing, from its hooks (running sessions only). */
  attention?: Attention;
  attention_at?: string;
  /** The tool the CLI runs, or asks permission for, right now. */
  activity?: Activity;
  /** The user drives it; orchestrators may only read it. */
  taken_over?: boolean;
}

/** The internal project the Brine agent ("Ask Brine") runs in. */
export const AGENT_PROJECT = "brine-agent";

/** Without Brine's own workspace, which is not a project of the person's. */
export function userProjects<T extends { name: string }>(projects: readonly T[]): T[] {
  return projects.filter((p) => p.name !== AGENT_PROJECT);
}

export type Attention = "working" | "waiting" | "done";

export interface Activity {
  tool: string;
  detail?: string;
}

/** What a session changed on its branch (GET /sessions/{id}/changes). */
export interface Changes {
  files: number;
  insertions: number;
  deletions: number;
  untracked: number;
  commits: number;
}

const VERBS: Record<string, string> = {
  bash: "$",
  run_shell_command: "$",
  edit: "Edit",
  multiedit: "Edit",
  replace: "Edit",
  notebookedit: "Edit",
  write: "Write",
  write_file: "Write",
  read: "Read",
  read_file: "Read",
  read_many_files: "Read",
  grep: "Search",
  search_file_content: "Search",
  glob: "Find",
  list_directory: "List",
  ls: "List",
  webfetch: "Fetch",
  web_fetch: "Fetch",
  websearch: "Search the web",
  google_web_search: "Search the web",
  task: "Agent",
  agent: "Agent",
  todowrite: "Plan",
};

/** How an activity reads on a card: "$ npm test", "Edit src/app.ts". */
export function activityText(a: Activity): { verb: string; detail: string } {
  const key = a.tool.toLowerCase();
  const verb = VERBS[key] ?? (key.startsWith("mcp__") ? a.tool.split("__").slice(1).join(" ") : a.tool);
  return { verb, detail: a.detail ?? "" };
}

/** Sessions that wait for you come first, then the newest. */
export function attentionFirst(list: readonly Session[]): Session[] {
  const rank = (s: Session) => (s.status === "running" && s.attention === "waiting" ? 0 : 1);
  return [...list].sort((a, b) => rank(a) - rank(b));
}

/** The card filter a session falls under. */
export type Phase = "waiting" | "working" | "done" | "paused" | "stopped";

export function phaseOf(s: Pick<Session, "status" | "attention">): Phase {
  switch (s.status) {
    case "running":
      return s.attention === "waiting" ? "waiting" : s.attention === "done" ? "done" : "working";
    case "creating":
      return "working";
    case "paused":
      return "paused";
    default:
      return "stopped";
  }
}

export interface Project {
  id: string;
  name: string;
  host_path: string;
  folder_id?: string;
}

export interface Folder {
  id: string;
  name: string;
  parent_id: string;
  position: number;
  created_at: string;
}

export interface FeedEvent {
  seq: number;
  type: string;
  time: string;
  data?: unknown;
}

export type SessionMap = ReadonlyMap<string, Session>;

/** Applies one event; returns the same map when nothing changed. Trashed sessions leave the list. */
export function applyEvent(sessions: SessionMap, e: FeedEvent): SessionMap {
  if (e.type === "session.updated") {
    const s = e.data as Session;
    const prev = sessions.get(s.id);
    if (s.status === "trashed" || s.status === "deleted") {
      if (!prev) return sessions;
      const next = new Map(sessions);
      next.delete(s.id);
      return next;
    }
    const next = new Map(sessions);
    // events carry no stats; keep the last known ones
    // events carry the whole session: a missing attention means none
    next.set(s.id, {
      ...prev,
      ...s,
      attention: s.attention,
      attention_at: s.attention_at,
      taken_over: s.taken_over,
      stats: s.stats ?? prev?.stats ?? null,
    });
    return next;
  }
  if (e.type === "session.deleted") {
    const { id } = e.data as { id: string };
    if (!sessions.has(id)) return sessions;
    const next = new Map(sessions);
    next.delete(id);
    return next;
  }
  return sessions;
}

/**
 * The sessions of a list. CPU and memory take the runtime seconds to measure,
 * so the list comes without them and keeps the last known ones.
 */
export function fromList(list: readonly Session[], known: SessionMap): SessionMap {
  return new Map(list.map((s) => [s.id, { ...s, stats: s.stats ?? known.get(s.id)?.stats ?? null }]));
}

/** Puts new measurements in the sessions; the list may have changed since they were asked for. */
export function withStats(sessions: SessionMap, measured: readonly Session[]): SessionMap {
  const next = new Map(sessions);
  for (const s of measured) {
    const prev = next.get(s.id);
    if (prev) next.set(s.id, { ...prev, stats: s.stats ?? null, container_state: s.container_state });
  }
  return next;
}

/**
 * The person's sessions: not the ones of Brine's own workspace (its machine,
 * where Ask Brine runs, lives in Ask Brine's Shell tab, and is never stopped
 * or deleted from a list).
 */
export function userSessions(sessions: SessionMap | readonly Session[]): Session[] {
  return [...sessions.values()].filter((s) => s.project !== AGENT_PROJECT);
}

/** Newest first. */
export function sortSessions(sessions: SessionMap | readonly Session[]): Session[] {
  return [...sessions.values()].sort(
    (a, b) => b.created_at.localeCompare(a.created_at) || a.name.localeCompare(b.name),
  );
}

/** The folder a session shows under: its own, else its project's ("" = unfiled). */
export function folderOf(s: Session, projects: readonly Project[]): string {
  if (s.folder_id) return s.folder_id;
  return projects.find((p) => p.id === s.project_id)?.folder_id ?? "";
}

/** Folder ids that count as "inside" id: the folder and its subfolders. */
export function folderScope(id: string, folders: readonly Folder[]): Set<string> {
  return new Set([id, ...folders.filter((f) => f.parent_id === id).map((f) => f.id)]);
}

export const CLI_LABEL: Record<CLI, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  antigravity: "Antigravity",
  local: "Local (beta)",
  shell: "Shell",
};

/** What the chip says. "Working" is a running agent; attention states come with hooks (Phase 4). */
export type Chip = "working" | "waiting" | "done" | "starting" | "paused" | "stopped" | "error";

export function chipOf(s: Pick<Session, "status" | "cli" | "attention">): { kind: Chip; label: string } {
  switch (s.status) {
    case "running":
      if (s.attention === "waiting") return { kind: "waiting", label: "Needs you" };
      if (s.attention === "done") return { kind: "done", label: "Done" };
      if (s.attention === "working") return { kind: "working", label: "Working" };
      return { kind: "working", label: s.cli === "shell" ? "Live" : "Running" };
    case "creating":
      return { kind: "starting", label: "Starting" };
    case "paused":
      return { kind: "paused", label: "Paused" };
    case "error":
      return { kind: "error", label: "Error" };
    default:
      return { kind: "stopped", label: "Stopped" };
  }
}

export function formatMem(bytes: number): string {
  if (bytes >= 1 << 30) return `${(bytes / (1 << 30)).toFixed(1)} GiB`;
  return `${Math.round(bytes / (1 << 20))} MiB`;
}

export function formatBytes(bytes: number): string {
  if (bytes >= 1e9) return `${(bytes / 1e9).toFixed(1)} GB`;
  if (bytes >= 1e6) return `${Math.round(bytes / 1e6)} MB`;
  if (bytes >= 1e3) return `${Math.round(bytes / 1e3)} KB`;
  return `${bytes} B`;
}

export function ago(iso: string, now = Date.now()): string {
  const s = Math.max(0, (now - Date.parse(iso)) / 1000);
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 48 * 3600) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} days ago`;
}

export function plural(n: number, word: string): string {
  return t(`{0} ${word}${singular(n) ? "" : "s"}`, n);
}

/** When the trash deletes a session for good: "deletes in 3 days". */
export function deletesIn(trashedAt: string, days: number, now = Date.now()): string {
  const left = Date.parse(trashedAt) + days * 86_400_000 - now;
  if (left <= 3_600_000) return "deletes soon";
  if (left < 86_400_000) return `deletes in ${Math.ceil(left / 3_600_000)} h`;
  return `deletes in ${plural(Math.ceil(left / 86_400_000), "day")}`;
}
