// The project's Files screen: hand edits to the project's main, as a draft
// that is reviewed and sent, and the .env files Brine keeps out of git
// (internal/projfiles, docs/files-tab.md).
import { ApiError } from "./api";
import type { Diff } from "./tasks";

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
  /** Main's and the draft's changes are both in it, with markers. */
  conflict?: boolean;
  /** A .env file Brine keeps for the project. */
  outside_git?: boolean;
}

export type ChangeStatus = "added" | "modified" | "deleted" | "conflict";

export interface Change {
  path: string;
  status: ChangeStatus;
}

export interface Sent {
  commit: string;
  to: string;
  branch?: string;
  pr?: string;
  at: string;
  title: string;
  by?: string;
  result?: string;
}

/** The working copy against main. */
export interface FilesState {
  project: string;
  default: string;
  base: string;
  main: string;
  /** Commits main has that the draft is not on. */
  behind: number;
  changes: Change[];
  fetch_error?: string;
  sent?: Sent;
}

export interface EnvFile {
  path: string;
  size: number;
  vars: number;
}

const q = (o: Record<string, string>) => new URLSearchParams(o).toString();

async function send<T>(method: string, url: string, body?: string, json = false): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, {
      method,
      credentials: "same-origin",
      headers:
        body === undefined ? undefined : { "Content-Type": json ? "application/json" : "application/octet-stream" },
      body,
      signal: AbortSignal.timeout(5 * 60_000),
    });
  } catch {
    throw new ApiError("Can't reach Brine. Check that it is running and this device is still connected.", 0);
  }
  if (res.status === 204) return undefined as T;
  const j = (await res.json().catch(() => ({}))) as T & { error?: string };
  if (!res.ok) throw new ApiError(j.error ?? `HTTP ${res.status}`, res.status, j);
  return j;
}

/** Where a file lives: the git working copy, or Brine's .env store. */
export type Place = "git" | "env";

/** The Files screen's calls for one project. */
export function filesApi(project: string) {
  const p = `/api/v1/projects/${encodeURIComponent(project)}`;
  const at = (place: Place) => (place === "env" ? `${p}/env` : `${p}/files`);
  return {
    open: (fetchRemote = true) => send<FilesState>("GET", `${p}/files${fetchRemote ? "" : "?fetch=0"}`),
    tree: (path: string) => send<{ entries: WorkEntry[]; truncated: boolean }>("GET", `${p}/files/tree?${q({ path })}`),
    read: (place: Place, path: string) => send<WorkFile>("GET", `${at(place)}/file?${q({ path })}`),
    /** version: the one replaced; undefined for a new file; "any" overwrites. */
    save: (place: Place, path: string, content: string, version?: string) =>
      send<{ version: string }>("PUT", `${at(place)}/file?${q(version ? { path, version } : { path })}`, content),
    remove: (place: Place, path: string) => send<void>("DELETE", `${at(place)}/file?${q({ path })}`),
    mkdir: (path: string) => send<void>("POST", `${p}/files/dir?${q({ path })}`),
    move: (path: string, to: string) => send<void>("POST", `${p}/files/move?${q({ path, to })}`),
    discard: (path = "") => send<FilesState>("POST", `${p}/files/discard?${q({ path })}`),
    bringIn: () => send<FilesState>("POST", `${p}/files/bring-in`),
    resolve: (path: string, side: "mine" | "main") =>
      send<FilesState>("POST", `${p}/files/resolve?${q({ path, side })}`),
    diff: () => send<Diff>("GET", `${p}/files/diff`),
    send: (message: string, asBranch = false) =>
      send<Sent>("POST", `${p}/files/send`, JSON.stringify({ message, as_branch: asBranch }), true),
    env: () => send<{ files: EnvFile[] }>("GET", `${p}/env`),
    applyEnv: () =>
      send<{ files: number; sessions: { session: string; failed?: Record<string, string>; error?: string }[] }>(
        "POST",
        `${p}/env/apply`,
      ),
  };
}
export type FilesApi = ReturnType<typeof filesApi>;

/** What main got through Files since a session started. */
export const mainNews = {
  get: (s: string) => send<{ news: Sent | null }>("GET", `/api/v1/sessions/${encodeURIComponent(s)}/main-news`),
  bring: (s: string) => send<{ ref: string }>("POST", `/api/v1/sessions/${encodeURIComponent(s)}/main-news/bring`),
  dismiss: (s: string) => send<void>("POST", `/api/v1/sessions/${encodeURIComponent(s)}/main-news/dismiss`),
};

/** The 409's code: main moved on, or the default branch is protected. */
export function errorCode(e: unknown): string | undefined {
  return e instanceof ApiError ? (e.body as { code?: string } | undefined)?.code : undefined;
}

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
  place: Place;
  /** It has conflict markers to solve. */
  conflicted: boolean;
  /** The content as last read or saved. */
  saved: string;
  version: string;
  text: string;
  /** The file changed on disk while there were unsaved edits. */
  conflict?: { version: string; text: string } | "gone";
}

export type OpenAction =
  | { t: "edit"; text: string }
  | { t: "saved"; text: string; version: string }
  /** What a later read found on disk (null: the file is gone). */
  | { t: "disk"; file: WorkFile | null }
  /** Drop the edits and take what is on disk. */
  | { t: "reload" };

export const isDirty = (o: Open) => o.text !== o.saved;

export function opened(f: WorkFile): Open {
  return {
    path: f.path,
    place: f.outside_git ? "env" : "git",
    conflicted: !!f.conflict,
    saved: f.content,
    text: f.content,
    version: f.version,
  };
}

export function openReducer(o: Open, a: OpenAction): Open {
  switch (a.t) {
    case "edit":
      return { ...o, text: a.text };
    case "saved":
      return {
        ...o,
        saved: a.text,
        version: a.version,
        conflict: undefined,
        conflicted: o.conflicted && hasMarkers(a.text),
      };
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

/** Whether text still has git's conflict markers. */
export function hasMarkers(text: string): boolean {
  return /^(<<<<<<<|>>>>>>>)( |$)/m.test(text);
}

/** "3 changes not sent", for the draft bar. */
export function draftLabel(n: number): string {
  return n === 1 ? "1 change not sent" : `${n} changes not sent`;
}

export function formatSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}
