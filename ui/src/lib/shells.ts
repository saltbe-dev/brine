/** The CLI's own tab. Extra shells are "sh-1", "sh-2"… (see the daemon's session/shells.go). */
export const MAIN_TAB = "main";

export function isShellId(id: string): boolean {
  return /^sh-[1-9][0-9]?$/.test(id);
}

/** Tab text: the first shell is just "shell", the rest are numbered. */
export function shellLabel(id: string): string {
  const n = Number(id.replace(/^sh-/, ""));
  return n > 1 ? `shell ${n}` : "shell";
}

/** Which tab to show after closing `closed`: its left neighbour, else the CLI. */
export function tabAfterClose(shells: string[], closed: string): string {
  const i = shells.indexOf(closed);
  return i > 0 ? shells[i - 1]! : MAIN_TAB;
}

/** The tab with the session's web server (components/preview.tsx). */
export const PREVIEW_TAB = "preview";

/** The tab with the session's files and an editor (components/files.tsx). */
export const FILES_TAB = "files";

/** Keeps the active tab if it still exists; otherwise falls back to the CLI. */
export function resolveTab(shells: string[], active: string): string {
  return active === MAIN_TAB || active === PREVIEW_TAB || active === FILES_TAB || shells.includes(active)
    ? active
    : MAIN_TAB;
}
