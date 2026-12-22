// The Files tab: a session's clone, read and edited by hand. The daemon does
// the work in the session's container (internal/session/workfiles.go).
import { ApiError } from "./api";

/** Must match session.MaxEdit. */
export const MAX_EDIT = 1 << 20;

export interface WorkEntry {
  name: string;
  dir?: boolean;
  link?: boolean;
  size: number;
}

export interface WorkFile {
  path: string;
  size: number;
  binary?: boolean;
  too_large?: boolean;
  content: string;
  version: string;
  /** A .env git does not ignore: saving it would let it be committed. */
  committable?: boolean;
}

const base = (s: string) => `/api/v1/sessions/${encodeURIComponent(s)}/work`;
const q = (o: Record<string, string>) => new URLSearchParams(o).toString();

async function send<T>(method: string, url: string, body?: string): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, {
      method,
      credentials: "same-origin",
      headers: body === undefined ? undefined : { "Content-Type": "application/octet-stream" },
      body,
      signal: AbortSignal.timeout(60_000),
    });
  } catch {
    throw new ApiError("Can't reach Brine. Check that it is running and this device is still connected.", 0);
  }
  if (res.status === 204) return undefined as T;
  const j = (await res.json().catch(() => ({}))) as T & { error?: string };
  if (!res.ok) throw new ApiError(j.error ?? `HTTP ${res.status}`, res.status);
  return j;
}

export const workApi = {
  tree: (s: string, path: string) =>
    send<{ entries: WorkEntry[]; truncated: boolean }>("GET", `${base(s)}/tree?${q({ path })}`),
  read: (s: string, path: string) => send<WorkFile>("GET", `${base(s)}/file?${q({ path })}`),
  /** version: the one replaced; undefined for a new file; "any" overwrites. */
  save: (s: string, path: string, content: string, version?: string) =>
    send<{ version: string; committable: boolean }>(
      "PUT",
      `${base(s)}/file?${q(version ? { path, version } : { path })}`,
      content,
    ),
  mkdir: (s: string, path: string) => send<void>("POST", `${base(s)}/dir?${q({ path })}`),
  move: (s: string, path: string, to: string) => send<void>("POST", `${base(s)}/move?${q({ path, to })}`),
  remove: (s: string, path: string) => send<void>("DELETE", `${base(s)}/file?${q({ path })}`),
};

export const isConflict = (e: unknown) => e instanceof ApiError && e.status === 409;

export function baseName(p: string): string {
  return p.slice(p.lastIndexOf("/") + 1);
}

export function parentOf(p: string): string {
  const i = p.lastIndexOf("/");
  return i < 0 ? "" : p.slice(0, i);
}

export function joinPath(dir: string, name: string): string {
  return dir ? `${dir}/${name}` : name;
}

/** .env and .env.*: their values are secrets. */
export function isEnvFile(p: string): boolean {
  const b = baseName(p);
  return b === ".env" || b.startsWith(".env.");
}

/** Folders that are big and made by tools: shown dimmed, never opened by themselves. */
const HEAVY = new Set([
  "node_modules",
  "dist",
  "build",
  "out",
  "target",
  "vendor",
  "coverage",
  "__pycache__",
  ".venv",
  "venv",
  ".next",
  ".nuxt",
  ".svelte-kit",
  ".turbo",
  ".cache",
  ".parcel-cache",
  ".gradle",
]);
export const isHeavy = (name: string) => HEAVY.has(name);

/** Folders first, then by name, as people sort them. */
export function sortEntries(l: readonly WorkEntry[]): WorkEntry[] {
  return [...l].sort(
    (a, b) =>
      Number(!!b.dir) - Number(!!a.dir) ||
      a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" }),
  );
}

/** What is wrong with a new file or folder name, or null. A name may hold "/" to make it in a subfolder. */
export function nameProblem(name: string): string | null {
  const n = name.trim();
  if (!n) return "Type a name.";
  if ([...n].some((c) => c < " " || c === "\u007f" || c === "\\"))
    return "The name has a character Brine does not accept.";
  if (n.startsWith("/")) return "The name must be inside the session.";
  const parts = n.split("/");
  if (parts.some((p) => p === "..")) return "The name must be inside the session.";
  if (parts.some((p) => p === ".git")) return "git's own folder is not edited by hand.";
  if (parts.some((p) => p === "" || p === ".")) return "The name has an empty part.";
  return null;
}

/** Languages the editor highlights; each one loads only when a file needs it. */
export type Lang =
  | "js"
  | "jsx"
  | "ts"
  | "tsx"
  | "json"
  | "css"
  | "html"
  | "markdown"
  | "python"
  | "yaml"
  | "go"
  | "rust"
  | "sql"
  | "shell"
  | "toml"
  | "dockerfile"
  | "env";

const BY_EXT: Record<string, Lang> = {
  js: "js",
  mjs: "js",
  cjs: "js",
  jsx: "jsx",
  ts: "ts",
  mts: "ts",
  cts: "ts",
  tsx: "tsx",
  json: "json",
  jsonc: "json",
  webmanifest: "json",
  css: "css",
  scss: "css",
  html: "html",
  htm: "html",
  svg: "html",
  xml: "html",
  vue: "html",
  svelte: "html",
  md: "markdown",
  mdx: "markdown",
  markdown: "markdown",
  py: "python",
  yml: "yaml",
  yaml: "yaml",
  go: "go",
  rs: "rust",
  sql: "sql",
  sh: "shell",
  bash: "shell",
  zsh: "shell",
  toml: "toml",
  ini: "toml",
  cfg: "toml",
  conf: "toml",
  properties: "env",
};

export function languageOf(p: string): Lang | null {
  const b = baseName(p).toLowerCase();
  if (isEnvFile(b) || b === ".envrc") return b === ".envrc" ? "shell" : "env";
  if (b === "dockerfile" || b.startsWith("dockerfile.") || b.endsWith(".dockerfile")) return "dockerfile";
  if (b === "makefile" || b === ".bashrc" || b === ".zshrc" || b === ".profile") return "shell";
  if (b === "go.mod" || b === "go.sum") return null;
  const i = b.lastIndexOf(".");
  return i > 0 || (i === 0 && b.length > 1) ? (BY_EXT[b.slice(i + 1)] ?? null) : null;
}

/** One value in a .env file. */
export interface EnvValue {
  key: string;
  /** Offsets in the text: the value, quotes included. */
  from: number;
  to: number;
  /** Where its line ends. */
  lineEnd: number;
}

const ENV_LINE = /^([ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_.-]*)[ \t]*=[ \t]*)(.*?)[ \t]*$/;

/** The values of KEY=value lines: comments and empty values are left alone. */
export function envValues(text: string): EnvValue[] {
  const out: EnvValue[] = [];
  let at = 0;
  for (const line of text.split("\n")) {
    const m = ENV_LINE.exec(line.replace(/\r$/, ""));
    if (m && m[3]) {
      // A comment after an unquoted value is not part of it.
      let v = m[3];
      if (!/^["']/.test(v)) v = v.replace(/[ \t]+#.*$/, "");
      if (v)
        out.push({ key: m[2]!, from: at + m[1]!.length, to: at + m[1]!.length + v.length, lineEnd: at + line.length });
    }
    at += line.length + 1;
  }
  return out;
}

/** The file open in the editor, and what is on disk if that moved on. */
export interface Open {
  path: string;
  /** The content as last read or saved. */
  saved: string;
  version: string;
  text: string;
  committable: boolean;
  /** The file changed on disk while there were unsaved edits. */
  conflict?: { version: string; text: string } | "gone";
}

export type OpenAction =
  | { t: "edit"; text: string }
  | { t: "saved"; text: string; version: string; committable: boolean }
  /** What a later read found on disk (null: the file is gone). */
  | { t: "disk"; file: WorkFile | null }
  /** Drop the edits and take what is on disk. */
  | { t: "reload" };

export const isDirty = (o: Open) => o.text !== o.saved;

export function opened(f: WorkFile): Open {
  return { path: f.path, saved: f.content, text: f.content, version: f.version, committable: !!f.committable };
}

export function openReducer(o: Open, a: OpenAction): Open {
  switch (a.t) {
    case "edit":
      return { ...o, text: a.text };
    case "saved":
      return { ...o, saved: a.text, version: a.version, committable: a.committable, conflict: undefined };
    case "disk": {
      const f = a.file;
      if (!f) return isDirty(o) ? { ...o, conflict: "gone" } : o;
      if (f.version === o.version || f.binary || f.too_large) return o.conflict ? { ...o, conflict: undefined } : o;
      // Nothing of ours to lose: follow the disk, as editors do.
      if (!isDirty(o)) return { ...o, saved: f.content, text: f.content, version: f.version, conflict: undefined };
      return { ...o, conflict: { version: f.version, text: f.content } };
    }
    case "reload":
      return o.conflict && o.conflict !== "gone"
        ? { ...o, saved: o.conflict.text, text: o.conflict.text, version: o.conflict.version, conflict: undefined }
        : o;
  }
}

export function formatSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}
