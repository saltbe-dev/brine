// Per-device preferences (Settings → Theme). Other paired devices keep their own.
import { useSyncExternalStore } from "react";
import { isLanguage, type Language } from "./languages";
import type { CLI } from "./sessions";

export type Theme = "graphite" | "navy" | "light" | "oled";

export type { Language };

export interface Prefs {
  theme: Theme;
  language: Language;
  termFontSize: number;
  /** A short chime when a session needs you or finishes. */
  sound: boolean;
  /** System notifications while Brine's tab is in the background. */
  notify: boolean;
  /** This browser is subscribed to Web Push (works with the tab closed). */
  push: boolean;
  /** Session ids this device stays quiet about. */
  mutes: string[];
  /** The CLI new tasks use (the last one picked on this device). */
  taskCli: CLI;
  /** Commands saved in the terminal's command palette. */
  termCommands: string[];
}

const KEY = "brine.prefs";
// The desktop app shows native notifications from the start; browsers ask first.
const desktop = typeof navigator !== "undefined" && navigator.userAgent.includes("BrineDesktop/");
const DEFAULTS: Prefs = {
  theme: "graphite",
  language: "auto",
  termFontSize: 13,
  sound: false,
  notify: desktop,
  push: false,
  mutes: [],
  taskCli: "claude",
  termCommands: [],
};
const listeners = new Set<() => void>();

/** The terminal's text sizes, in px. */
export const TERM_FONT_MIN = 9;
export const TERM_FONT_MAX = 24;

/** A terminal text size within the allowed range. */
export function clampFont(n: number): number {
  return Math.round(Math.min(TERM_FONT_MAX, Math.max(TERM_FONT_MIN, n)));
}

export const THEME_IDS: readonly Theme[] = ["graphite", "navy", "light", "oled"];

/** The CLIs a task can run (a plain shell cannot do a task). */
export const TASK_CLIS: readonly CLI[] = ["claude", "codex", "gemini", "antigravity"];

/** The browser chrome colour (meta theme-color) for a theme. */
export function themeColor(t: Theme): string {
  return { graphite: "#0f0f10", navy: "#050d1b", light: "#f4f4f5", oled: "#000000" }[t];
}

/** Saved preferences from storage, with defaults for anything missing or unknown. */
export function parsePrefs(raw: string | null): Prefs {
  if (!raw) return DEFAULTS;
  const p = { ...DEFAULTS, ...(JSON.parse(raw) as Partial<Prefs>) };
  if (!THEME_IDS.includes(p.theme)) p.theme = DEFAULTS.theme;
  if (!isLanguage(p.language)) p.language = DEFAULTS.language;
  if (!TASK_CLIS.includes(p.taskCli)) p.taskCli = DEFAULTS.taskCli;
  if (!Array.isArray(p.termCommands)) p.termCommands = [];
  p.termCommands = p.termCommands.filter((c): c is string => typeof c === "string" && c.trim() !== "").slice(0, 50);
  if (typeof p.termFontSize !== "number" || !Number.isFinite(p.termFontSize)) p.termFontSize = DEFAULTS.termFontSize;
  p.termFontSize = clampFont(p.termFontSize);
  return p;
}

function load(): Prefs {
  try {
    return parsePrefs(localStorage.getItem(KEY));
  } catch {
    /* private mode or bad JSON */
  }
  return DEFAULTS;
}

let current = typeof localStorage === "undefined" ? DEFAULTS : load();

export function applyTheme(p: Prefs = current): void {
  document.documentElement.dataset.theme = p.theme;
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", themeColor(p.theme));
}

export function setPrefs(patch: Partial<Prefs>): void {
  current = { ...current, ...patch };
  try {
    localStorage.setItem(KEY, JSON.stringify(current));
  } catch {
    /* ignore */
  }
  applyTheme(current);
  listeners.forEach((l) => l());
}

export function savedLanguage(): Language {
  return current.language;
}

/** Changes the language and loads the page again: many texts are constants. */
export function setLanguage(l: Language): void {
  if (l === current.language) return;
  setPrefs({ language: l });
  location.reload();
}

export function usePrefs(): Prefs {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => current,
  );
}
