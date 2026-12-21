// The Vicent tab: Saltbe's creative copilot, run by Brine in a container of
// its own and shown in a frame (internal/vicent, docs/vicent-tab.md). One
// shared copy of its state, kept current by `vicent.status` events and
// fetched again whenever the event feed reconnects.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { feed } from "./feed";

export type VicentState =
  | "absent"
  | "installing"
  | "off"
  | "preparing"
  | "resuming"
  | "ready"
  | "paused"
  | "no-account"
  | "no-memory"
  | "unresponsive"
  | "old-image"
  | "failed";

export interface VicentStatus {
  state: VicentState;
  message?: string;
  installed: boolean;
  external?: boolean;
  version?: string;
  /** The latest release: "checking", "available" or "none" (Coming soon). */
  release: "checking" | "available" | "none";
  release_version?: string;
  release_size?: number;
  update?: boolean;
  install?: { phase: "download" | "install" | "done" | "failed"; done: number; total: number; error?: string };
  hidden: boolean;
  data_bytes: number;
  app_bytes: number;
  /** Why this device or address cannot open it: view-only, cloudflare, unavailable. */
  blocked?: string;
  can_manage: boolean;
}

/** null: not asked yet; "off": this Brine has no Vicent tab (--vicent-ports off). */
type Value = VicentStatus | null | "off";

let value: Value = null;
const listeners = new Set<() => void>();
let started = false;
let wasConnected = false;

function set(v: Value): void {
  value = v;
  for (const l of listeners) l();
}

/** Applies a new status; an event has no per-device fields, which stay. */
export function merge(prev: Value, next: Partial<VicentStatus>): VicentStatus {
  const base = prev && prev !== "off" ? prev : ({ can_manage: false } as VicentStatus);
  return {
    ...base,
    ...next,
    blocked: next.blocked ?? base.blocked,
    can_manage: next.can_manage ?? base.can_manage,
  };
}

export function refreshVicent(check = false): Promise<void> {
  return api
    .vicent(check)
    .then((s) => set(merge(value, s)))
    .catch((e: unknown) => {
      if (e instanceof ApiError && e.status === 404) set("off");
    });
}

function start(): void {
  if (started) return;
  started = true;
  feed.on("vicent.status", (d) => {
    if (value !== "off") set(merge(value, d as Partial<VicentStatus>));
  });
  feed.subscribe(() => {
    const c = feed.getSnapshot().connected;
    if (c && !wasConnected) void refreshVicent();
    wasConnected = c;
  });
  void refreshVicent();
}

/** Vicent's status, or null until known, or "off" for a Brine without the tab. */
export function useVicent(): Value {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      start();
      return () => listeners.delete(l);
    },
    () => value,
  );
}

export const vicent = {
  install: () => api.installVicent().then((s) => set(merge(value, s))),
  cancel: () => api.cancelVicent().then((s) => set(merge(value, s))),
  start: () => api.startVicent().then((s) => set(merge(value, s))),
  restart: () => api.restartVicent().then((s) => set(merge(value, s))),
  remove: (data: "keep" | "delete") => api.removeVicent(data).then((s) => set(merge(value, s))),
  setHidden: (hidden: boolean) => api.setVicentHidden(hidden).then((s) => set(merge(value, s))),
};

// ---------- the frame

/** Brine's route for a path inside Vicent: /vicent/projects/x?y=1. */
export function routeFor(path: string): string {
  const p = safePath(path);
  return p === "/" ? "/vicent" : "/vicent" + p;
}

/** The path inside Vicent that Brine's address names (pathname and query). */
export function pathFromLocation(pathname: string, search: string): string {
  const rest = pathname.replace(/^\/vicent(?=\/|$)/, "") || "/";
  return safePath(rest + search);
}

/** A path on Vicent's own origin, or "/": never another origin, never Brine's own pages there. */
export function safePath(p: unknown): string {
  if (typeof p !== "string" || p.length > 2048 || !p.startsWith("/") || p.startsWith("//") || /[\\\s]/.test(p))
    return "/";
  if (p.startsWith("/__brine/")) return "/";
  try {
    const u = new URL(p, "http://x");
    if (u.origin !== "http://x") return "/";
    return u.pathname + u.search + u.hash;
  } catch {
    return "/";
  }
}

/**
 * Whether an open frame stays in this state: the same Vicent keeps running
 * (a pause too). Any other state (it fell, or starts again) means a new
 * frame once it is ready, since the old page lost its connections.
 */
export function keepsFrame(state: string | undefined): boolean {
  return state === "ready" || state === "paused";
}

/** A message from Vicent's interface (the contract allows only these two). */
export type VicentMessage = { kind: "ready" } | { kind: "route"; path: string };

/**
 * Reads a postMessage from Vicent: only from the frame's own window and
 * origin, and only {vicent:"ready"} or {vicent:"route", path}.
 */
export function readVicentMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): VicentMessage | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { vicent?: unknown; path?: unknown } | null;
  if (typeof d !== "object" || d === null) return null;
  if (d.vicent === "ready") return { kind: "ready" };
  if (d.vicent === "route" && typeof d.path === "string") return { kind: "route", path: safePath(d.path) };
  return null;
}

/** The message that tells Vicent where to go: {brine:"route", path}. */
export function routeMessage(path: string): { brine: "route"; path: string } {
  return { brine: "route", path: safePath(path) };
}

/** What the tab says for a state, and the action it offers. */
export function vicentMessage(state: string): {
  title: string;
  text: string;
  action?: "accounts" | "restart" | "retry";
  wait?: boolean;
} {
  switch (state) {
    case "off":
    case "resuming":
    case "paused":
      return { title: "Opening Vicent", text: "Vicent is coming back where you left it.", wait: true };
    case "preparing":
      return {
        title: "Getting Vicent ready",
        text: "The first time takes a minute: Brine is setting up Vicent's own isolated space on this computer.",
        wait: true,
      };
    case "ready":
      return { title: "", text: "", wait: true };
    case "no-account":
      return {
        title: "Connect an account",
        text: "Vicent works with the accounts connected in Brine: Claude Code, Codex, Gemini CLI or Antigravity. Connect one in Settings → Accounts, then come back.",
        action: "accounts",
      };
    case "no-memory":
      return {
        title: "Not enough free memory",
        text: "This computer does not have enough free memory to start Vicent right now. Close some sessions or apps, then try again.",
        action: "retry",
      };
    case "unresponsive":
      return {
        title: "Vicent stopped responding",
        text: "Restarting it keeps your projects. Anything not saved in the last moment may be lost.",
        action: "restart",
      };
    case "old-image":
      return {
        title: "Brine needs an update",
        text: "The session image on this computer is older than this Brine. Update Brine in Settings → Updates, then open Vicent again.",
      };
    case "view-only":
      return {
        title: "This device can only watch",
        text: "Vicent can change your projects, so it opens only on devices with full access.",
      };
    case "cloudflare":
      return {
        title: "Not available at this address",
        text: "Vicent is not available through Cloudflare Tunnel, which publishes one address for Brine. Open Brine on this computer, on your local network or over Tailscale.",
      };
    case "unavailable":
      return {
        title: "Not available at this address",
        text: "Open Brine on this computer, on your local network or over Tailscale to use Vicent.",
      };
  }
  return { title: "Vicent could not start", text: "Something went wrong while starting Vicent.", action: "retry" };
}
