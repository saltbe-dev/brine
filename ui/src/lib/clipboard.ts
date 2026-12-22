// The clipboard, also where the browser gives pages no clipboard API: Brine
// opened over plain HTTP from another computer.

export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* not allowed: try the old way */
  }
  try {
    const before = document.activeElement as HTMLElement | null;
    const el = document.createElement("textarea");
    el.value = text;
    el.style.cssText = "position:fixed;top:0;left:0;opacity:0";
    document.body.append(el);
    el.select();
    const ok = document.execCommand("copy");
    el.remove();
    before?.focus();
    return ok;
  } catch {
    return false;
  }
}

/** What a copy button shows: "copied" only when the text is on the clipboard. */
export type CopyState = "idle" | "copied" | "failed";

/** The short warning when the browser refuses. */
export const COPY_FAILED = "Could not copy. Select the text and copy it by hand.";

/** Copies text and tells set how it went, then back to idle after a moment. */
export async function copyWith(text: string, set: (s: CopyState) => void, ms = 1500): Promise<boolean> {
  const ok = await copyText(text);
  set(ok ? "copied" : "failed");
  setTimeout(() => set("idle"), ok ? ms : ms * 2);
  return ok;
}

/** Copies text; a failure goes to onError (for menu items, which show no state). */
export function copyOr(text: string, onError: (m: string) => void): void {
  void copyText(text).then((ok) => ok || onError(COPY_FAILED));
}

/** What the clipboard holds, for a Paste button. Null: the browser does not let a button read it. */
export async function readClipboard(): Promise<{ text: string; files: File[] } | null> {
  if (!navigator.clipboard) return null;
  try {
    if (navigator.clipboard.read) {
      const files: File[] = [];
      for (const item of await navigator.clipboard.read()) {
        if (item.types.includes("text/plain"))
          return { text: await (await item.getType("text/plain")).text(), files: [] };
        const img = item.types.find((t) => t.startsWith("image/"));
        if (img)
          files.push(new File([await item.getType(img)], `image.${img.slice(6).replace(/\W.*/, "")}`, { type: img }));
      }
      return { text: "", files };
    }
    return { text: await navigator.clipboard.readText(), files: [] };
  } catch {
    return null;
  }
}

const MAX_COPY = 1 << 20;

/**
 * The text in an OSC 52 sequence: how tmux and the CLIs hand a selection to
 * the terminal. Null for anything else, also for a program that asks to read
 * the clipboard: that is never answered.
 */
export function osc52(data: string): string | null {
  const i = data.indexOf(";");
  const b64 = data.slice(i + 1);
  if (i < 0 || !b64 || b64 === "?" || b64.length > MAX_COPY) return null;
  try {
    return new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)));
  } catch {
    return null;
  }
}

/** Cuts input into frames the server takes (it closes on one over 64 KiB). */
export function frames(b: Uint8Array, size = 32 * 1024): Uint8Array[] {
  const out: Uint8Array[] = [];
  for (let i = 0; i < b.length; i += size) out.push(b.subarray(i, i + size));
  return out;
}
