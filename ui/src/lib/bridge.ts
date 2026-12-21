// The bridge between a session and Vicent (internal/vicent, bridge.go;
// docs/vicent-tab.md): "Open in Vicent" sends a copy of a session's site to
// Vicent, and "Send to Brine" brings Vicent's changes back through a review.
// Nothing enters the session's code before the person accepts.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { feed } from "./feed";
import type { Diff } from "./tasks";

export interface BridgeOpen {
  session: string;
  port: number;
  paths: string[];
  replace?: boolean;
  /** The answer about the app's .env settings: "yes", "no", or "" (keep the last one, or ask). */
  settings?: "yes" | "no" | "";
  /** Resume or start the session when it is off. */
  start?: boolean;
}

export interface BridgeOpened {
  project: string;
  path: string;
  session: string;
  missing?: string[];
  /** The session's own web server answers. */
  server: boolean;
  stills: number;
  settings?: string;
}

/** A review waiting for the person (Vicent's changes, never applied yet). */
export interface BridgeReview {
  project: string;
  session: string;
  session_name: string;
  base: string;
  head: string;
  diff: Diff;
  conflicts: string[];
  /** The session's agent is at work: accepting waits for it. */
  working: boolean;
  /** Vicent's changes cannot be told apart from the session's uncommitted edits: no commit. */
  uncommitted?: boolean;
  by: string;
  at: string;
}

export interface BridgeResult {
  session: string;
  commit?: string;
  files: number;
  can_undo: boolean;
  /** Brought into the work tree without a commit. */
  uncommitted?: boolean;
}

export interface BridgeInfo {
  project: string;
  session: string;
  session_name?: string;
  session_status?: string;
  settings: "" | "yes" | "no";
  accepted: { files: number; at: string } | null;
  tunnel: { up: boolean; ports: number[] };
  /** The session's own web server, the one the copy came from, still listens. */
  server?: boolean;
  review: BridgeReview | null;
  /** Vicent's work on the project, when Vicent runs. */
  run?: { id: string; state: string; cli?: string; resets_at?: number } | null;
}

const CLI_NAMES: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  antigravity: "Antigravity",
};

/** A run stopped at its CLI's usage limit, in plain words; "" otherwise. */
export function limitText(run: BridgeInfo["run"], locale?: string): string {
  if (!run || run.state !== "limit") return "";
  const who = run.cli && CLI_NAMES[run.cli] ? CLI_NAMES[run.cli]! : "The account Vicent uses";
  if (!run.resets_at) return `${who} reached its usage limit, so Vicent stopped. When it works again is not known.`;
  const at = new Date(run.resets_at).toLocaleString(locale, {
    weekday: "short",
    hour: "numeric",
    minute: "2-digit",
  });
  return `${who} reached its usage limit, so Vicent stopped. It works again ${at}.`;
}

/** What the feed says of a review. */
export interface ReviewNote {
  project: string;
  session: string;
  session_name: string;
  files: number;
  conflicts: number;
  by: string;
  state: "ready" | "accepted" | "dismissed" | "agent" | "replaced";
}

export interface SettingsFile {
  name: string;
  vars: string[];
}

/** A refusal of the bridge, by the code in its answer. */
export type BridgeProblem =
  | { code: "unsent"; project: string; path: string; files: string[] }
  | { code: "settings"; files: SettingsFile[] }
  | { code: "session-off"; state: string }
  | { code: "start"; state: string; message: string }
  | { code: "conflict"; files: string[] }
  | {
      code: "old" | "absent" | "working" | "nothing" | "changed" | "none" | "blocked" | "view-only" | "error";
      message: string;
    };

const strings = (v: unknown, max = 300): string[] =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === "string").slice(0, max) : [];

/** Reads an error of the bridge's calls into what the UI acts on. */
export function bridgeProblem(e: unknown): BridgeProblem {
  const message = e instanceof Error ? e.message : String(e);
  const b = (e instanceof ApiError && typeof e.body === "object" && e.body ? e.body : {}) as Record<string, unknown>;
  const str = (k: string) => (typeof b[k] === "string" ? b[k] : "");
  switch (b.code) {
    case "unsent":
      return { code: "unsent", project: str("project"), path: str("path"), files: strings(b.files) };
    case "settings": {
      const files = Array.isArray(b.files)
        ? (b.files as unknown[]).flatMap((f) => {
            const o = f as { name?: unknown; vars?: unknown } | null;
            return o && typeof o.name === "string" ? [{ name: o.name, vars: strings(o.vars) }] : [];
          })
        : [];
      return { code: "settings", files };
    }
    case "session-off":
      return { code: "session-off", state: str("state") };
    case "start":
      return { code: "start", state: str("state"), message };
    case "conflict":
      return { code: "conflict", files: strings(b.files) };
    case "old":
    case "absent":
    case "working":
    case "nothing":
    case "changed":
    case "none":
    case "blocked":
    case "view-only":
      return { code: b.code, message };
  }
  return { code: "error", message };
}

const PROJECT = /^[A-Za-z0-9_-]{1,64}$/;

/**
 * Reads {vicentSend:{project}} ("Send to Brine") from Vicent's frame: only
 * from the frame's own window and origin, and only a well-formed id.
 */
export function readSendMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): string | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { vicentSend?: { project?: unknown } } | null;
  if (typeof d !== "object" || d === null || typeof d.vicentSend !== "object" || d.vicentSend === null) return null;
  const p = d.vicentSend.project;
  return typeof p === "string" && PROJECT.test(p) ? p : null;
}

/**
 * Vicent's page asks Brine to pick a repository to give a project as a
 * reference: {vicentPickRepo: {project}}, from the frame only. Brine shows
 * the list; Vicent never sees it.
 */
export function readPickRepoMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): string | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { vicentPickRepo?: { project?: unknown } } | null;
  if (typeof d !== "object" || d === null || typeof d.vicentPickRepo !== "object" || d.vicentPickRepo === null)
    return null;
  const p = d.vicentPickRepo.project;
  return typeof p === "string" && PROJECT.test(p) ? p : null;
}

/** The CLIs Vicent may ask Brine to connect. */
export const VICENT_CLIS = ["claude", "codex", "gemini", "antigravity"] as const;

/**
 * Vicent's page asks Brine to connect a CLI's account: {vicentConnect: {cli}},
 * from the frame only. Brine opens Settings → Accounts at that CLI.
 */
export function readConnectMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): string | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { vicentConnect?: { cli?: unknown } } | null;
  if (typeof d !== "object" || d === null || typeof d.vicentConnect !== "object" || d.vicentConnect === null)
    return null;
  const c = d.vicentConnect.cli;
  return typeof c === "string" && (VICENT_CLIS as readonly string[]).includes(c) ? c : null;
}

/** Tells Vicent the review closed and nothing was brought into the session. */
export function reviewClosedMessage(project: string): { type: "brineReviewClosed"; project: string } {
  return { type: "brineReviewClosed", project };
}

/**
 * Vicent's page asks Brine to ask about the app's settings again:
 * {type: "vicentSettings", project}, from the frame only.
 */
export function readSettingsMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): string | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { type?: unknown; project?: unknown } | null;
  if (typeof d !== "object" || d === null || d.type !== "vicentSettings") return null;
  return typeof d.project === "string" && PROJECT.test(d.project) ? d.project : null;
}

/** Tells Vicent its changes were accepted. */
export function returnedMessage(project: string): { vicentReturned: { project: string } } {
  return { vicentReturned: { project } };
}

/** The project a /vicent address shows (/vicent/p/<id>), or null. */
export function projectOfPath(pathname: string): string | null {
  const m = /^\/vicent\/p\/([^/?#]+)/.exec(pathname);
  if (!m) return null;
  let p: string;
  try {
    p = decodeURIComponent(m[1] ?? "");
  } catch {
    return null;
  }
  return PROJECT.test(p) ? p : null;
}

export const OPEN_STEPS = ["session", "starting", "copying", "stills", "sending", "tunnel"] as const;
export const REVIEW_STEPS = ["starting", "reading", "comparing"] as const;

/** What a step of an open or a review says. */
export function stepLabel(step: string): string {
  switch (step) {
    case "session":
      return "Starting the session";
    case "starting":
      return "Waking Vicent";
    case "copying":
      return "Copying the session's code";
    case "stills":
      return "Taking a picture of each screen";
    case "sending":
      return "Sending the copy to Vicent";
    case "tunnel":
      return "Connecting to the session's server";
    case "reading":
      return "Reading Vicent's changes";
    case "comparing":
      return "Comparing them with the session";
  }
  return "Working";
}

/** Steps done, the one now, and those to come, for a list of steps. */
export function stepStates(steps: readonly string[], now: string | null): ("done" | "now" | "todo")[] {
  const i = now ? steps.indexOf(now) : -1;
  return steps.map((_, k) => (i < 0 ? (k === 0 ? "now" : "todo") : k < i ? "done" : k === i ? "now" : "todo"));
}

/** What the tab says when Vicent cannot start. */
export function startText(state: string): string {
  switch (state) {
    case "no-account":
      return "Vicent works with the accounts connected in Brine: Claude Code, Codex, Gemini CLI or Antigravity. Connect one in Settings → Accounts, then try again.";
    case "no-memory":
      return "This computer does not have enough free memory to start Vicent right now. Close some sessions or apps, then try again.";
    case "old-image":
      return "The session image on this computer is older than this Brine. Update Brine in Settings → Updates.";
  }
  return "Vicent could not start. Try again in a moment.";
}

// ---------- the reviews waiting, and the one shown

let reviews: ReviewNote[] = [];
/** The review sheet: which project, and whether it must ask Vicent first ("Send to Brine"). */
let shown: { project: string; fetch: boolean } | null = null;
let post: ((msg: object) => void) | null = null;
const listeners = new Set<() => void>();
let started = false;
let wasConnected = false;

function emit(): void {
  for (const l of listeners) l();
}

/** Applies a "vicent.review" event to the list of reviews waiting. */
export function applyNote(list: ReviewNote[], n: ReviewNote): ReviewNote[] {
  const rest = list.filter((r) => r.project !== n.project);
  return n.state === "ready" ? [...rest, n] : rest;
}

function readNote(d: unknown): ReviewNote | null {
  const o = d as Partial<ReviewNote> | null;
  if (!o || typeof o.project !== "string" || !PROJECT.test(o.project) || typeof o.state !== "string") return null;
  return {
    project: o.project,
    session: typeof o.session === "string" ? o.session : "",
    session_name: typeof o.session_name === "string" ? o.session_name : "",
    files: typeof o.files === "number" ? o.files : 0,
    conflicts: typeof o.conflicts === "number" ? o.conflicts : 0,
    by: typeof o.by === "string" ? o.by : "",
    state: o.state,
  };
}

function load(): void {
  api
    .bridgeReviews()
    .then((r) => {
      reviews = (r.reviews ?? []).flatMap((n) => readNote(n) ?? []);
      emit();
    })
    .catch(() => {});
}

function start(): void {
  if (started) return;
  started = true;
  feed.on("vicent.review", (d) => {
    const n = readNote(d);
    if (!n) return;
    reviews = applyNote(reviews, n);
    emit();
  });
  feed.subscribe(() => {
    const c = feed.getSnapshot().connected;
    if (c && !wasConnected) load();
    wasConnected = c;
  });
  load();
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  start();
  return () => listeners.delete(l);
}

/** The reviews waiting for the person. */
export function useReviews(): ReviewNote[] {
  return useSyncExternalStore(subscribe, () => reviews);
}

/** The review sheet to show, if any. */
export function useShownReview(): { project: string; fetch: boolean } | null {
  return useSyncExternalStore(subscribe, () => shown);
}

export const bridge = {
  /** Shows the review of a project; fetch asks Vicent for its changes first. */
  show(project: string, fetch: boolean): void {
    if (shown?.project === project && !fetch) return;
    shown = { project, fetch };
    emit();
  },
  close(): void {
    shown = null;
    emit();
  },
  /** How to tell Vicent's frame something (set by the frame's host, on its own origin). */
  setReply(fn: ((msg: object) => void) | null): void {
    post = fn;
  },
  /** Vicent's changes were accepted. */
  returned(project: string): void {
    post?.(returnedMessage(project));
  },
  /** The review closed without bringing anything (Not now, ×, Escape). */
  closedWithout(project: string): void {
    post?.(reviewClosedMessage(project));
  },
};
