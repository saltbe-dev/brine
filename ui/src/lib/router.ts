// A tiny router: a handful of routes are not worth a dependency.
import { useSyncExternalStore } from "react";

const listeners = new Set<() => void>();
window.addEventListener("popstate", () => listeners.forEach((l) => l()));

/** Asked before leaving the page (unsaved edits in the Files tab); false stays. */
let leaveGuard: (() => boolean) | null = null;
export function setLeaveGuard(g: (() => boolean) | null): void {
  leaveGuard = g;
}

export function navigate(path: string, replace = false): void {
  if (path === location.pathname) return;
  if (leaveGuard && !leaveGuard()) return;
  if (replace) history.replaceState(null, "", path);
  else history.pushState(null, "", path);
  listeners.forEach((l) => l());
}

export function usePath(): string {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => location.pathname,
  );
}

/** Which sessions the list shows. */
export type View =
  | { kind: "all" }
  | { kind: "live" }
  | { kind: "unfiled" }
  | { kind: "folder"; id: string }
  | { kind: "project"; name: string };

export type SettingsTab =
  | "accounts"
  | "agent"
  | "devices"
  | "memory"
  | "local-ai"
  | "notifications"
  | "network"
  | "storage"
  | "theme"
  | "updates"
  | "account";
export const SETTINGS_TABS: SettingsTab[] = [
  "accounts",
  "agent",
  "devices",
  "memory",
  "local-ai",
  "notifications",
  "network",
  "storage",
  "theme",
  "updates",
  // "account" (the Saltbe account) is not listed: Settings adds it unless
  // the account is turned off (BRINE_SALTBE_URL=off).
];

function settingsTab(b: string | undefined): SettingsTab {
  if (b === "account") return "account";
  // The old Remotes tab: its switch is under Notifications now.
  if (b === "remotes") return "notifications";
  return SETTINGS_TABS.includes(b as SettingsTab) ? (b as SettingsTab) : "accounts";
}

export type Route =
  | { name: "sessions"; view: View }
  | { name: "terminal"; session: string }
  | { name: "files"; project: string }
  | { name: "brine"; tab: "chat" | "shell"; thread: string | null }
  | { name: "trash" }
  | { name: "tasks" }
  | { name: "task"; id: string }
  | { name: "memory"; id: string | null }
  | { name: "settings"; tab: SettingsTab }
  | { name: "welcome" }
  | { name: "vicent" }
  | { name: "chip" }
  | { name: "gunter" }
  | { name: "pair" }
  | { name: "auth" }
  | { name: "connect" };

export function match(path: string): Route {
  const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
  const [a, b] = seg;
  switch (a) {
    case undefined:
      return { name: "sessions", view: { kind: "all" } };
    case "auth":
      return { name: "auth" };
    case "pair":
      return { name: "pair" };
    case "connect":
      return { name: "connect" };
    case "welcome":
      return { name: "welcome" };
    case "vicent":
      // The rest of the address is the path inside Vicent (lib/vicent.ts).
      return { name: "vicent" };
    case "chip":
      // Chip's own screens move inside its frame, not in Brine's address.
      return { name: "chip" };
    case "gunter":
      return { name: "gunter" };
    case "trash":
      return { name: "trash" };
    case "tasks":
      return b ? { name: "task", id: b } : { name: "tasks" };
    case "memory":
      return { name: "memory", id: b ?? null };
    case "live":
      return { name: "sessions", view: { kind: "live" } };
    case "unfiled":
      return { name: "sessions", view: { kind: "unfiled" } };
    case "f":
      if (b) return { name: "sessions", view: { kind: "folder", id: b } };
      break;
    case "p":
      if (b && seg[2] === "files") return { name: "files", project: b };
      if (b) return { name: "sessions", view: { kind: "project", name: b } };
      break;
    case "s":
      if (b) return { name: "terminal", session: b };
      break;
    case "brine":
      if (b === "shell") return { name: "brine", tab: "shell", thread: null };
      if (b === "c" && seg[2]) return { name: "brine", tab: "chat", thread: seg[2] };
      return { name: "brine", tab: "chat", thread: null };
    case "settings":
      return { name: "settings", tab: settingsTab(b) };
  }
  return { name: "sessions", view: { kind: "all" } };
}

export function viewPath(v: View): string {
  switch (v.kind) {
    case "all":
      return "/";
    case "live":
      return "/live";
    case "unfiled":
      return "/unfiled";
    case "folder":
      return `/f/${encodeURIComponent(v.id)}`;
    case "project":
      return `/p/${encodeURIComponent(v.name)}`;
  }
}

/** The project's Files screen. */
export const filesPath = (project: string) => `/p/${encodeURIComponent(project)}/files`;
