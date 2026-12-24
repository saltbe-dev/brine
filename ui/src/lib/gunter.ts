// The Gunter tab: Saltbe's MCP firewall and security audits, run by Brine in
// a container of its own (internal/gunter, docs/gunter-tab.md). One shared
// copy of its status, kept current by `gunter.status` events and fetched
// again whenever the event feed reconnects. Everything Gunter, an MCP server
// or a session says is untrusted: the tab shows it as plain text only.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { feed } from "./feed";

export type GunterState =
  "absent" | "installing" | "off" | "starting" | "ready" | "unreachable" | "old-image" | "failed";

export type GunterMode = "off" | "find" | "fix";

export interface GunterProject {
  id: string;
  name: string;
  path: string;
  mode: GunterMode | "";
  /** Why Gunter cannot read this project's folder. */
  problem?: string;
}

export interface GunterServer {
  name: string;
  upstream?: string;
  command?: string[];
  has_token?: boolean;
}

export interface GunterStatus {
  state: GunterState;
  message?: string;
  enabled: boolean;
  installed: boolean;
  /** Run from BRINE_GUNTER_BIN: not installed nor updated by Brine. */
  external?: boolean;
  version?: string;
  /** The release this Brine installs; none while no release is pinned. */
  pinned?: string;
  update?: boolean;
  install?: { phase: "download" | "install" | "done" | "failed"; done: number; total: number; error?: string };
  health?: { ok: boolean; version: string; killed: boolean; policy_error?: string; intel_error?: string };
  projects: GunterProject[] | null;
  servers: GunterServer[] | null;
  fix_cli: string;
  can_manage: boolean;
}

export interface GunterFinding {
  id: string;
  rule?: string;
  title?: string;
  severity?: string;
  file?: string;
  line?: number;
  what?: string;
  why?: string;
  fix?: string;
}

export type GunterFixStatus = "fixing" | "waiting" | "retesting" | "ready" | "needs_human" | "approved" | "cancelled";

export interface GunterFix {
  job: string;
  project_id: string;
  project: string;
  branch: string;
  base: string;
  finding: GunterFinding;
  attempt: number;
  max_attempts: number;
  session_id?: string;
  session_name?: string;
  status: GunterFixStatus;
  note?: string;
  ready?: { head: string; title: string; body: string; diffstat: string };
  help?: { title: string; attempts: string[] | null };
  pr?: string;
  /** The branch a merge would go into now (Gunter's `base` is a commit id). */
  target?: string;
  /** The branch the fix was merged into. */
  merged_into?: string;
  updated: string;
}

/** null: not asked yet; "off": this Brine has no Gunter tab. */
type Value = GunterStatus | null | "off";

let value: Value = null;
const listeners = new Set<() => void>();
let started = false;
let wasConnected = false;

function set(v: Value): void {
  value = v;
  for (const l of listeners) l();
}

/** Applies a new status; an event has no per-device fields, which stay. */
export function merge(prev: Value, next: Partial<GunterStatus>): GunterStatus {
  const base = prev && prev !== "off" ? prev : ({ can_manage: false } as GunterStatus);
  return { ...base, ...next, can_manage: next.can_manage ?? base.can_manage };
}

export function refreshGunter(): Promise<void> {
  return api
    .gunter()
    .then((s) => set(merge(value, s)))
    .catch((e: unknown) => {
      if (e instanceof ApiError && e.status === 404) set("off");
    });
}

function start(): void {
  if (started) return;
  started = true;
  feed.on("gunter.status", (d) => {
    if (value !== "off") set(merge(value, d as Partial<GunterStatus>));
  });
  // Its project list is Brine's: a project added, changed or removed changes it.
  for (const e of ["project.added", "project.updated", "project.removed"]) feed.on(e, () => void refreshGunter());
  feed.subscribe(() => {
    const c = feed.getSnapshot().connected;
    if (c && !wasConnected) void refreshGunter();
    wasConnected = c;
  });
  void refreshGunter();
}

/** Gunter's status, or null until known, or "off" for a Brine without it. */
export function useGunter(): Value {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      start();
      return () => listeners.delete(l);
    },
    () => value,
  );
}

const apply = (p: Promise<GunterStatus>) => p.then((s) => set(merge(value, s)));

export const gunter = {
  install: () => apply(api.installGunter()),
  cancel: () => apply(api.cancelGunter()),
  remove: (deleteData: boolean) => apply(api.removeGunter(deleteData)),
  setEnabled: (on: boolean) => apply(api.setGunterEnabled(on)),
  restart: () => apply(api.restartGunter()),
  setProject: (id: string, mode: GunterMode) => apply(api.setGunterProject(id, mode)),
  putServer: (name: string, s: Parameters<typeof api.putGunterServer>[1]) => apply(api.putGunterServer(name, s)),
  deleteServer: (name: string) => apply(api.deleteGunterServer(name)),
  setFixCLI: (cli: string) => apply(api.setGunterFixCLI(cli)),
};

/** Whether a fix waits on the person. */
export function fixNeedsYou(f: GunterFix): boolean {
  return f.status === "ready" || f.status === "needs_human" || f.status === "waiting";
}

/**
 * Splits a server's command line into its words: spaces separate them,
 * double quotes keep spaces inside one. Nothing is run by a shell.
 */
export function splitCommand(line: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quoted = false;
  let has = false;
  for (const ch of line) {
    if (ch === '"') {
      quoted = !quoted;
      has = true;
    } else if (!quoted && /\s/.test(ch)) {
      if (has) out.push(cur);
      cur = "";
      has = false;
    } else {
      cur += ch;
      has = true;
    }
  }
  if (has) out.push(cur);
  return out;
}

/** A server's name as Gunter takes it (no dot: Codex reads it in a dotted key). */
export function serverNameOK(name: string): boolean {
  return /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(name) && !["brine", "browser"].includes(name.toLowerCase());
}

/** Seconds left before a deadline, never below 0. */
export function secondsLeft(deadline: string, now = Date.now()): number {
  const t = Date.parse(deadline);
  if (Number.isNaN(t)) return 0;
  return Math.max(0, Math.ceil((t - now) / 1000));
}
