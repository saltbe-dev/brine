// The Preview tab: a session's web server (a dev server such as Vite) in a
// frame next to its terminal. The daemon serves it from an origin of its own
// (internal/preview); everything here only reads states and builds links.

/** A port a web server listens on in the session's container. */
export interface PreviewPort {
  port: number;
  process?: string;
}

/** States of the daemon (internal/preview, plus "cloudflare" from the API). */
export type PreviewState =
  | "ok"
  | "no-server"
  | "port-closed"
  | "starting"
  | "session-off"
  | "creating"
  | "restarting"
  | "lost"
  | "old-image"
  | "busy"
  | "expired"
  | "frame-refused"
  | "no-preview-port"
  | "view-only"
  | "unavailable"
  | "cloudflare";

export interface PreviewInfo {
  state: PreviewState;
  ports: PreviewPort[];
  message?: string;
}

/** What the user sees for each state, and whether it clears up by itself. */
export function previewMessage(state: PreviewState, port?: number): { text: string; retry: boolean } {
  const p = port ?? 0;
  switch (state) {
    case "ok":
      return { text: "", retry: false };
    case "no-server":
      return {
        text: "No web server is running in this session yet. Start one in the terminal (for example npm run dev); the preview opens by itself when it is up.",
        retry: true,
      };
    case "port-closed":
      return { text: `Nothing is listening on port ${p} any more. Choose another port, or start the server again.`, retry: true }; // prettier-ignore
    case "starting":
      return { text: `The server on port ${p} is starting. The preview opens by itself when it answers.`, retry: true };
    case "session-off":
      return { text: "This session is paused or stopped. Resume it to see the preview.", retry: true };
    case "creating":
      return { text: "This session is starting. The preview opens by itself when it is ready.", retry: true };
    case "restarting":
      return { text: "The session's container is not running right now. Trying again…", retry: true };
    case "lost":
      return { text: "Lost the connection to the session. Trying again…", retry: true };
    case "busy":
      return { text: "Too many connections to this session at once. Trying again…", retry: true };
    case "expired":
      return { text: "The preview link expired. Opening it again…", retry: true };
    case "no-preview-port":
      return {
        text: "Every preview port is in use by other sessions. Close a preview or stop a session; this one opens when a port is free.",
        retry: true,
      };
    case "old-image":
      return {
        text: "This session was created from an older image, which has no preview. Create a new session to use it.",
        retry: false,
      };
    case "frame-refused":
      return { text: "This site does not allow being shown inside another page. Open it in a new tab.", retry: false };
    case "view-only":
      return {
        text: "This device can only watch, and previews are off for watching devices: clicking in a site can change its data. The owner can allow it in Settings.",
        retry: false,
      };
    case "cloudflare":
      return {
        text: "The preview is not available through Cloudflare Tunnel: the tunnel publishes one address for Brine, and a site served there would share Brine's own origin. Open Brine over your local network or Tailscale.",
        retry: false,
      };
    case "unavailable":
      return {
        text: "The preview is not available at this address. Open Brine on this computer, on your local network or over Tailscale.",
        retry: false,
      };
  }
  return { text: "Lost the connection to the session. Trying again…", retry: true };
}

/** Ports dev servers usually use, best first, for choosing among several. */
const LIKELY = [5173, 3000, 4321, 8080, 8000, 4200, 5000, 3001, 5174];

/**
 * The port to show: the one chosen before if it still listens, else the
 * likeliest dev server, else the lowest.
 */
export function choosePort(ports: PreviewPort[], remembered?: number): number | undefined {
  if (!ports.length) return undefined;
  if (remembered && ports.some((p) => p.port === remembered)) return remembered;
  for (const l of LIKELY) if (ports.some((p) => p.port === l)) return l;
  return [...ports].sort((a, b) => a.port - b.port)[0]!.port;
}

/** A message posted by the daemon's own pages inside the frame. */
export interface FrameMessage {
  state: PreviewState;
  port?: number;
  ports?: PreviewPort[];
}

/**
 * Reads a postMessage, but only from the frame's own origin: the site in the
 * frame runs there too, so a message is a hint to refresh, never a command.
 */
export function readFrameMessage(e: { origin: string; data: unknown }, frameURL: string | null): FrameMessage | null {
  if (!frameURL) return null;
  let origin: string;
  try {
    origin = new URL(frameURL).origin;
  } catch {
    return null;
  }
  if (e.origin !== origin || typeof e.data !== "object" || e.data === null) return null;
  const m = (e.data as { brinePreview?: unknown }).brinePreview;
  if (typeof m !== "object" || m === null) return null;
  const state = (m as { state?: unknown }).state;
  if (typeof state !== "string" || !/^[a-z-]{2,20}$/.test(state)) return null;
  const port = (m as { port?: unknown }).port;
  return { state: state as PreviewState, port: typeof port === "number" ? port : undefined };
}

/** The sandbox of the frame: the site runs, but cannot reach the page around it. */
export const FRAME_SANDBOX = [
  "allow-scripts",
  "allow-same-origin",
  "allow-forms",
  "allow-modals",
  "allow-popups",
  "allow-downloads",
].join(" ");

/** Phone and desktop widths. */
export type PreviewWidth = "desktop" | "phone";
export const PHONE_WIDTH = 390;

const PORT_KEY = "brine.preview.port.";
const WIDTH_KEY = "brine.preview.width";

export function rememberedPort(session: string): number | undefined {
  const n = Number(localStorage.getItem(PORT_KEY + session));
  return Number.isInteger(n) && n > 0 ? n : undefined;
}

export function rememberPort(session: string, port: number): void {
  localStorage.setItem(PORT_KEY + session, String(port));
}

export function rememberedWidth(): PreviewWidth {
  return localStorage.getItem(WIDTH_KEY) === "phone" ? "phone" : "desktop";
}

export function rememberWidth(w: PreviewWidth): void {
  localStorage.setItem(WIDTH_KEY, w);
}

/** A state from an API error body ({error, state}), if it has one. */
export function stateOf(body: unknown): PreviewState | undefined {
  const s = (body as { state?: unknown } | undefined)?.state;
  return typeof s === "string" ? (s as PreviewState) : undefined;
}

// --- Select mode: the selector the daemon puts in the site's pages
// (internal/preview/pick.js) reports what the person points at.

/** An element as the selector describes it. Untrusted: the site can forge it. */
export interface PickedElement {
  tag: string;
  id?: string;
  classes?: string[];
  text?: string;
  selector?: string;
  html?: string;
  attrs?: Record<string, string>;
  box?: { x: number; y: number; w: number; h: number };
  style?: Record<string, string>;
  component?: { framework?: string; name?: string; file?: string };
}

export type PickWhere = "before" | "after" | "inside";

export type PickMessage =
  | { kind: "ready" }
  | { kind: "cancel" }
  /** A move was sent and the page has since changed where the element is. */
  | { kind: "applied" }
  /** Where the page is now (an answer to "page"): the first screen of "Open in Vicent". */
  | { kind: "page"; page: string }
  | { kind: "select"; el: PickedElement; page: string }
  | { kind: "move"; el: PickedElement; target: PickedElement; where: PickWhere; page: string };

/**
 * Commands to the selector. "undo" drops the move shown (the page itself is
 * never changed); "sent" drops it too and watches for the agent's change.
 */
export type PickCommand = "on" | "off" | "clear" | "undo" | "sent" | "page";

const PICK_ATTRS = ["href", "src", "alt", "aria-label", "role", "data-testid", "name", "type", "placeholder"];
const PICK_STYLES = ["color", "background-color", "font-size", "font-weight", "padding", "margin", "border-radius", "display", "gap"]; // prettier-ignore

/** A string from the frame: control characters out, at most max characters. */
function str(v: unknown, max: number): string | undefined {
  if (typeof v !== "string") return undefined;
  // eslint-disable-next-line no-control-regex
  const s = v.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029\u202a-\u202e\u2066-\u2069]+/g, " ").trim();
  if (!s) return undefined;
  return s.length > max ? s.slice(0, max - 1) + "…" : s;
}

function num(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? Math.max(-1e7, Math.min(1e7, Math.round(v))) : undefined;
}

function record(v: unknown): Record<string, unknown> | null {
  return typeof v === "object" && v !== null && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
}

function readElement(v: unknown): PickedElement | null {
  const o = record(v);
  if (!o || typeof o.tag !== "string" || !/^[a-z][a-z0-9-]{0,40}$/.test(o.tag)) return null;
  const el: PickedElement = { tag: o.tag };
  const id = str(o.id, 100);
  if (id) el.id = id;
  if (Array.isArray(o.classes)) {
    const cl = o.classes
      .slice(0, 6)
      .map((c) => str(c, 60))
      .filter((c): c is string => !!c);
    if (cl.length) el.classes = cl;
  }
  for (const [k, max] of [
    ["text", 80],
    ["selector", 300],
    ["html", 300],
  ] as const) {
    const s = str(o[k], max);
    if (s) el[k] = s;
  }
  const attrs = record(o.attrs);
  if (attrs) {
    const a: Record<string, string> = {};
    for (const k of PICK_ATTRS) {
      const s = str(attrs[k], 200);
      if (s) a[k] = s;
    }
    if (Object.keys(a).length) el.attrs = a;
  }
  const box = record(o.box);
  if (box) {
    const [x, y, w, h] = [num(box.x), num(box.y), num(box.w), num(box.h)];
    if (x !== undefined && y !== undefined && w !== undefined && h !== undefined) el.box = { x, y, w, h };
  }
  const style = record(o.style);
  if (style) {
    const st: Record<string, string> = {};
    for (const k of PICK_STYLES) {
      const s = str(style[k], 80);
      if (s) st[k] = s;
    }
    if (Object.keys(st).length) el.style = st;
  }
  const c = record(o.component);
  if (c) {
    const comp: NonNullable<PickedElement["component"]> = {};
    const fw = str(c.framework, 20);
    if (fw && /^(react|vue|svelte)$/.test(fw)) comp.framework = fw;
    const name = str(c.name, 80);
    if (name) comp.name = name;
    const file = str(c.file, 200);
    if (file) comp.file = file;
    if (comp.name || comp.file) el.component = comp;
  }
  return el;
}

/** The page's path in the site: always starting with "/". */
function readPage(v: unknown): string {
  const s = str(v, 500);
  return s && s.startsWith("/") && !s.startsWith("//") ? s : "/";
}

/**
 * Reads a message of the selector. The site runs in the frame's origin and
 * can post anything there, so it must come from the frame (origin, and
 * window when given) and everything in it is checked and cut to size. It
 * only ever fills the panel; nothing reaches the session before Send.
 */
export function readPickMessage(
  e: { origin: string; data: unknown; source?: unknown },
  frameURL: string | null,
  frame?: unknown,
): PickMessage | null {
  if (!frameURL) return null;
  let origin: string;
  try {
    origin = new URL(frameURL).origin;
  } catch {
    return null;
  }
  if (e.origin !== origin || (frame !== undefined && e.source !== frame)) return null;
  const m = record(record(e.data)?.brinePick);
  if (!m) return null;
  switch (m.kind) {
    case "ready":
    case "cancel":
    case "applied":
      return { kind: m.kind };
    case "page":
      return { kind: "page", page: readPage(m.page) };
    case "select": {
      const el = readElement(m.el);
      return el ? { kind: "select", el, page: readPage(m.page) } : null;
    }
    case "move": {
      const el = readElement(m.el);
      const target = readElement(m.target);
      const where = m.where;
      if (!el || !target || (where !== "before" && where !== "after" && where !== "inside")) return null;
      return { kind: "move", el, target, where, page: readPage(m.page) };
    }
  }
  return null;
}

/** A command for the selector, posted to the frame's origin only. */
export function pickCommand(cmd: PickCommand): { brinePick: { cmd: PickCommand } } {
  return { brinePick: { cmd } };
}

/** "button.btn · Buy now": an element in a few words. */
export function pickSummary(el: PickedElement): string {
  let s = el.tag + (el.id ? `#${el.id}` : el.classes?.[0] ? `.${el.classes[0]}` : "");
  const text = el.text ?? el.attrs?.["aria-label"] ?? el.attrs?.alt;
  if (text) s += ` · ${text.length > 40 ? text.slice(0, 39) + "…" : text}`;
  return s;
}

/**
 * Text for the agent, in English whatever the UI's language: a tagged
 * template is never taken for a UI text (ui/i18n/transform.ts).
 */
function en(parts: TemplateStringsArray, ...values: unknown[]): string {
  return parts.reduce((out, p, i) => out + String(values[i - 1]) + p);
}

/** The lines describing an element for the agent. */
function elementLines(el: PickedElement): string[] {
  const out = [`  ${el.html ?? `<${el.tag}>`}`];
  if (el.selector) out.push(en`  selector: ${el.selector}`);
  const c = el.component;
  if (c?.name && c.file) out.push(en`  component: ${c.name} (${c.file})`);
  else if (c?.name || c?.file) out.push(en`  component: ${c.name ?? c.file}`);
  const facts: string[] = [];
  if (el.box) facts.push(`${el.box.w}×${el.box.h}` + en` at ` + `(${el.box.x}, ${el.box.y})`);
  const st = el.style ?? {};
  const bg = st["background-color"];
  const shown = bg && !/^(transparent|rgba\(0, ?0, ?0, ?0\))$/.test(bg);
  if (st.color) facts.push(en`color ${st.color}` + (shown ? en` on ${bg}` : ""));
  if (st["font-size"]) facts.push(st["font-size"] + (st["font-weight"] ? `/${st["font-weight"]}` : ""));
  if (facts.length) out.push(`  ${facts.join(" · ")}`);
  return out;
}

/**
 * The request for the session's agent, in English (the agent reads it, not
 * the person). The page's address is the site's own: localhost and its port
 * inside the session, not the preview's.
 */
export function buildPickPrompt(
  pick: Extract<PickMessage, { kind: "select" | "move" }>,
  note: string,
  sitePort: number,
): string {
  const where = `http://localhost:${sitePort}${pick.page}`;
  const text = note.trim();
  const lines: string[] = [];
  if (pick.kind === "select") {
    lines.push(en`In the preview (${where}) I selected this element:`, ...elementLines(pick.el));
    lines.push(en`Change: ${text}`);
  } else {
    lines.push(en`In the preview (${where}) I dragged an element to a new place. Move this element:`);
    lines.push(...elementLines(pick.el));
    lines.push(pick.where === "inside" ? en`to inside this one (as its last child):` : en`to ${pick.where} this one:`);
    lines.push(...elementLines(pick.target));
    lines.push(en`Change the source code so the page renders in this order.`);
    if (text) lines.push(en`Notes: ${text}`);
  }
  return lines.join("\n");
}
