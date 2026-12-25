// The terminal's tools: find, text size and the command palette
// (components/term-tools.tsx). Pure, so it is tested without a terminal.
import { clampFont } from "./prefs";

/** What a key press in the terminal asks of its tools, if anything. */
export type TermKey = "find" | "bigger" | "smaller" | "reset" | "palette";

/**
 * A key press's tool. Cmd on a Mac; elsewhere Ctrl, with Shift for find and
 * the palette, since Ctrl+F and Ctrl+P belong to the shell.
 */
export function termKey(
  e: { key: string; code: string; metaKey: boolean; ctrlKey: boolean; altKey: boolean; shiftKey: boolean },
  mac: boolean,
): TermKey | null {
  const mod = mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
  if (!mod || e.altKey) return null;
  if (e.code === "KeyF" && (mac ? !e.shiftKey : e.shiftKey)) return "find";
  if (e.code === "KeyP" && e.shiftKey) return "palette";
  if (e.shiftKey && e.key !== "+") return null;
  if (e.key === "=" || e.key === "+") return "bigger";
  if (e.key === "-") return "smaller";
  if (e.key === "0") return "reset";
  return null;
}

/** The text size after a zoom step. */
export function zoomed(size: number, k: "bigger" | "smaller" | "reset", base = 13): number {
  if (k === "reset") return base;
  return clampFont(size + (k === "bigger" ? 1 : -1));
}

/** One entry of the command palette. */
export interface PaletteEntry {
  id: string;
  label: string;
  hint?: string;
  /** A command typed into the terminal and run. */
  run?: string;
  /** A saved command, which can be removed. */
  saved?: boolean;
}

/** Common commands, run in the terminal. */
// String.raw: commands are never translated (i18n/transform.ts skips tagged templates).
export const COMMON_COMMANDS: readonly string[] = [
  String.raw`git status`,
  String.raw`git log --oneline -15`,
  String.raw`git diff --stat`,
  String.raw`git pull`,
  String.raw`ls -la`,
  String.raw`clear`,
];

/**
 * The palette's entries for a query: the matching actions and commands, the
 * saved commands first; a query that is no command is offered to run and to
 * save.
 */
export function paletteEntries(
  query: string,
  actions: readonly PaletteEntry[],
  saved: readonly string[],
  canType: boolean,
): PaletteEntry[] {
  const q = query.trim();
  const has = (s: string) => s.toLowerCase().includes(q.toLowerCase());
  const commands: PaletteEntry[] = canType
    ? [
        ...saved.map((c) => ({ id: `saved:${c}`, label: c, run: c, saved: true })),
        ...COMMON_COMMANDS.filter((c) => !saved.includes(c)).map((c) => ({ id: `cmd:${c}`, label: c, run: c })),
      ]
    : [];
  const out = [...actions, ...commands].filter((e) => !q || has(e.label) || (e.hint ? has(e.hint) : false));
  if (canType && q && !saved.includes(q) && !COMMON_COMMANDS.includes(q)) {
    out.push({ id: "run", label: q, hint: "Run", run: q }, { id: "save", label: q, hint: "Save" });
  }
  return out;
}

/** The saved commands with one more (the newest first), or one fewer. */
export function savedWith(saved: readonly string[], cmd: string, remove = false): string[] {
  const c = cmd.trim();
  const rest = saved.filter((s) => s !== c);
  return remove || !c ? rest : [c, ...rest].slice(0, 50);
}
