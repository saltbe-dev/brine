import type { Changes, CLI, Folder, Project, Session } from "./sessions";
import type {
  Hit,
  Memory,
  MemoryBrief,
  MemoryDetail,
  MemoryPatch,
  MemorySettings,
  MemorySettingsPatch,
  MemoryStatus,
  NewMemory,
  Written,
} from "./memory";
import type {
  FitView,
  HardwareReport,
  LocalAIStatus,
  LocalCatalog,
  ModelPull,
  OtherRuntime,
  SessionModels,
} from "./local-ai";
import type { Diff, NewTask, Task } from "./tasks";
import type { PreviewInfo } from "./preview";
import type { VicentStatus } from "./vicent";
import type { GunterFix, GunterMode, GunterStatus } from "./gunter";
import type {
  BridgeInfo,
  BridgeOpen,
  BridgeOpened,
  BridgeResult,
  BridgeReview,
  ReviewNote,
  SettingsFile,
} from "./bridge";

/** The one message for a session image that is not here, whatever the runtime said. */
export function imageNotReady(image?: string): string {
  return image
    ? `The session image ${image} isn't ready. Run \`brine doctor\` on the computer running Brine.`
    : "The session image isn't ready. Run `brine doctor` on the computer running Brine.";
}

/** Whether a runtime's raw error is about a session image that is missing. */
export function isMissingImageText(msg: string): boolean {
  return /no such image|unable to find image|image not known|pull access denied|manifest unknown|repository does not exist/i.test(
    msg,
  );
}

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    /** The whole answer, for errors that carry more than a message. */
    readonly body?: unknown,
  ) {
    super(message);
  }
}

/** Called on any 401 so the app can show the sign-in screen. */
let onUnauthorized: () => void = () => {};
export function setUnauthorizedHandler(fn: () => void): void {
  onUnauthorized = fn;
}

async function call<T>(method: string, path: string, body?: unknown, timeoutMs?: number): Promise<T> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers: body === undefined ? undefined : { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: timeoutMs ? AbortSignal.timeout(timeoutMs) : undefined,
    });
  } catch (e) {
    if (e instanceof DOMException && e.name === "TimeoutError")
      throw new ApiError("Brine didn't answer in time. Is it still running? Try `brine doctor` on that computer.", 0);
    throw new ApiError("Can't reach Brine. Check that it is running and this device is still connected.", 0);
  }
  if (!res.ok) {
    let msg = `HTTP ${res.status}`;
    let j: { error?: string; code?: string; image?: string } | undefined;
    try {
      j = (await res.json()) as { error?: string; code?: string; image?: string };
      if (j.error) msg = j.error;
      if (j.code === "image_missing") msg = imageNotReady(j.image);
    } catch {
      /* not JSON */
    }
    if (res.status === 401 && !path.startsWith("/api/v1/pair") && !path.startsWith("/api/v1/auth/local"))
      onUnauthorized();
    throw new ApiError(msg, res.status, j);
  }
  if (res.status === 204) return undefined as T;
  if (res.headers.get("Content-Type")?.startsWith("text/plain")) return (await res.text()) as T;
  return (await res.json()) as T;
}

export interface Identity {
  owner: boolean;
  device_id?: string;
  name: string;
  /** A view-only device can watch but not type or change anything. */
  read_only?: boolean;
}

export interface Address {
  kind: "local" | "lan" | "tailscale" | "tunnel";
  url: string;
  secure: boolean;
}

export interface PairCode {
  code: string;
  expires_at: string;
  url: string;
  qr_svg?: string;
  addresses: Address[];
}

export type DeviceRole = "full" | "view";

export interface Device {
  id: string;
  name: string;
  role?: DeviceRole;
  created_at: string;
  last_seen_at: string;
}

export interface Usage {
  sessions: Record<string, number>;
  live: number;
  trash: number;
  spares: number;
  total: number;
  at: string;
}

export interface TrashSettings {
  enabled: boolean;
  days: number;
}

export interface Settings {
  trash: TrashSettings;
  vault: { where: string };
  max_active: number;
  version: string;
  runtime: { Backend: string; Flavor: string; Rootless: boolean; Version: string };
  data_dir: string;
  /** The session image: its name, and whether it exists on this computer. */
  image?: { name: string; ready: boolean };
  identity: Identity;
  pairing_ttl: number;
  full_access: boolean;
  host_setup: boolean;
  /** View-only devices may open session previews. */
  preview_viewers?: boolean;
  auto_update?: boolean;
  /** Left out by a daemon without memory. */
  memory?: MemorySettings;
  /** The repository watcher; null when the daemon has none. */
  watch?: WatchSettings | null;
}

export interface WatchSettings {
  enabled: boolean;
  interval_minutes: number;
  branches: string[];
}

/** One piece of news on a project's remote (watch.Update). */
export interface RepoUpdate {
  project_id: string;
  project: string;
  branch: string;
  default: boolean;
  kind: "moved" | "new" | "deleted";
  old?: string;
  new?: string;
  at: string;
}

export interface WatchProject {
  project_id: string;
  project: string;
  remote?: string;
  default_branch?: string;
  branches?: Record<string, string>;
  /** The remote has commits that the project's folder does not. */
  behind?: boolean;
  checked_at: string;
  error?: string;
}

/** What updating a project did (orch.ProjectUpdate); commits 0: up to date. */
export interface ProjectUpdate {
  branch: string;
  old: string;
  new: string;
  commits: number;
  /** The branch that keeps what the folder was at, when it had commits of its own. */
  backup?: string;
  merged?: boolean;
}

/** The project's folder and its remote both have commits of their own. */
export interface Diverged {
  branch: string;
  own: number;
  remote: number;
  commits: { id: string; subject: string }[];
  conflicts?: string[];
}

export interface WatchStatus {
  config: WatchSettings;
  checking: boolean;
  last_check?: string;
  next_check?: string;
  projects: WatchProject[];
  recent: RepoUpdate[];
}

export interface UpdateState {
  version: string;
  current?: string;
  branch?: string;
  mode?: "source" | "release";
  supported: boolean;
  why?: string;
  /** Why it is not supported, as a code with its values: see whyText in settings.tsx. */
  why_code?: "no-checkout" | "not-source" | "no-bin";
  why_args?: string[];
  latest?: string;
  available: boolean;
  notes?: string[];
  checked_at?: string;
  check_error?: string;
  checking: boolean;
  running: boolean;
  step?: string;
  lines: number;
  log?: string[];
  error?: string;
  restarting?: boolean;
  updated_from?: string;
}

export interface NetStatus {
  lan: { enabled: boolean; addresses: string[] | null; error?: string };
  tailscale: {
    enabled: boolean;
    state: string;
    auth_url?: string;
    hostname?: string;
    dns_name?: string;
    url?: string;
    https: boolean;
    magic_dns: boolean;
    error?: string;
  };
  cloudflare: {
    enabled: boolean;
    installed: boolean;
    version?: string;
    has_token: boolean;
    hostname?: string;
    state: string;
    error?: string;
  };
  addresses: Address[];
}

export interface NetChange {
  lan?: boolean;
  tailscale?: boolean;
  cloudflare?: { enabled: boolean; hostname: string; token?: string };
}

export interface SaltbeStatus {
  available: boolean;
  signed_in: boolean;
  profile?: { email: string; name: string; plan: string; signed_in: string };
  /** A sign-in by code in progress. */
  device?: SaltbeDevice;
}

/** Chip, Saltbe's memory for agents (GET /api/v1/chip). */
export interface ChipStatus {
  available: boolean;
  /** The person turned it on. */
  enabled: boolean;
  signed_in: boolean;
  /** The Saltbe sign-in was granted the chip scope. */
  scope: boolean;
  products: string[];
  has_chip: boolean;
  /** Brine uses Chip now (turned on, and the account has it). */
  active: boolean;
  url?: string;
  account_page?: string;
  health?: { reachable: boolean; vault: "online" | "offline" | "unknown"; error?: string };
  /** Set when Brine keeps the account's notes on this computer, sealed. */
  vault?: ChipVault;
  /**
   * Set while the account lost Chip and may still export its notes, until
   * then: Chip's tab shows them read only; sessions do not use Chip.
   */
  export?: { until: string; notes?: "vault" | "cloud" };
}

/** A frame of Chip's own screens (POST /api/v1/chip/embed): a ticket that works once, for a minute. */
export interface ChipEmbed {
  /** Chip's /embed page, the ticket in its fragment. */
  url: string;
  ticket: string;
  /** Chip's origin: where the frame's messages come from, and where the ticket goes. */
  origin: string;
  expires_in: number;
}

/** Brine as Chip's vault: its state, never what it keeps. */
export interface ChipVault {
  state: "connected" | "connecting" | "replaced" | "cloud" | "old-server" | "ended";
  last_sync?: string;
  /** Bytes the sealed notes take on disk. */
  size: number;
  error?: string;
}

export interface SaltbeDevice {
  user_code: string;
  url: string;
  expires_at: string;
}

export interface PushKeys {
  endpoint: string;
  p256dh: string;
  auth: string;
}

export type DeleteMode = "trash" | "keep" | "purge";

/** A repository the GitHub sign-in can reach; project is set once it was cloned. */
/** A repository to give Vicent: one of Brine's projects, or a GitHub one. */
export interface ReferenceSource {
  kind: "project" | "github";
  id: string;
  account?: string;
}

/** A repository Vicent may read for a project. */
export interface VicentReference {
  id: string;
  name: string;
  source: ReferenceSource;
  commit: string;
  at: string;
}

export interface GitHubRepo {
  full_name: string;
  description?: string;
  private: boolean;
  fork?: boolean;
  archived?: boolean;
  default_branch?: string;
  pushed_at?: string;
  project?: string;
  /** The GitHub account it was listed with, when one was asked for. */
  account?: string;
}

export type AccountID = "claude" | "codex" | "gemini" | "antigravity" | "github";
export type AccountMethod = "token" | "api_key" | "device";

/** One connected GitHub account ("github", "github-1a2b3c4d"). */
export interface GitHubAccount {
  id: string;
  /** The user name, once Brine asked GitHub for it. */
  login?: string;
  /** Used by the projects that did not choose an account. */
  default: boolean;
  connected_at: string;
}

/** One account card. The API never returns a token or key. */
export interface Account {
  id: AccountID;
  name: string;
  methods: AccountMethod[];
  connected: boolean;
  method?: AccountMethod;
  fingerprint?: string;
  connected_at?: string;
  sign_in_open: boolean;
  /** The model new sessions start with ("" = the CLI's own choice). */
  model?: string;
  /** What model can be set to ("default" = the CLI's choice); Claude Code only. */
  models?: string[];
  /** GitHub only: the accounts connected. */
  github?: GitHubAccount[];
  /** GitHub only: the account chosen by each project (by id) that chose one. */
  projects?: Record<string, string>;
}

/** A CLI on another computer waiting to be let in: three numbers, one of them right. */
export interface MCPRequest {
  id: string;
  name: string;
  options: number[];
  created_at: string;
  expires_at: string;
}

/** A computer whose CLI was let in. */
export interface MCPConnection {
  id: string;
  name: string;
  approved_by: string;
  created_at: string;
  last_used_at: string;
}

export type Autonomy = "ask" | "assist" | "autopilot";
export interface AgentInfo {
  mode: Autonomy;
  mcp_enabled: boolean;
  mcp_url?: string;
  /** Where brine is on the computer running it. */
  program?: string;
  /** The account Brine runs as, for SSH. */
  ssh_user?: string;
  pending: number;
  default_push: Record<string, boolean>;
  /** Projects whose rule is not the default, by project id. */
  rules: Record<string, ProjectRule>;
}
export type ProjectAccess = "allow" | "ask" | "never";
/** What the Brine agent may do in one project on its own. */
export interface ProjectRule {
  sessions: ProjectAccess;
  /** Sessions it started, running at once; 0 = no limit. */
  max_running: number;
}
export interface Approval {
  id: string;
  actor: string;
  action: string;
  target: string;
  summary: string;
  status: "pending" | "approved" | "denied" | "expired";
  created_at: string;
  decided_at?: string;
  decided_by?: string;
  /** When an outside request (Gunter's) is denied on its own. */
  expires_at?: string;
  /** Text from an MCP server or a session: shown as plain text only. */
  untrusted?: string;
}
export interface AuditEntry {
  id: number;
  at: string;
  actor: string;
  action: string;
  target: string;
  detail: string;
  outcome: string;
  /** What it counts as in the Autopilot digest. */
  kind?: "answer" | "start" | "stop" | "publish" | "plan" | "undo";
  /** The plan step it was for. */
  step?: number;
  session_id?: string;
  /** An answer's prompt, first line, and what was typed. Untrusted: shown as text only. */
  prompt?: string;
  answer?: string;
}

export type StepState = "todo" | "doing" | "blocked" | "done";
export interface PlanStep {
  n: number;
  text: string;
  session?: string;
  state: StepState;
  note?: string;
  updated_at: string;
}
export interface Plan {
  id: string;
  title: string;
  created_at: string;
  steps: PlanStep[];
}
/** A step as sent to PUT /api/v1/plan; was is the number it had, so it keeps its state. */
export interface StepIn {
  text: string;
  session?: string;
  state?: StepState;
  was?: number;
}
export interface DigestEntry extends AuditEntry {
  /** Undo is offered: the latest automatic answer in a running session. */
  undo?: boolean;
  undone?: boolean;
}
export interface Digest {
  mode: Autonomy;
  /** Autopilot is on: the window runs from since to now. Otherwise it is the last 24 hours. */
  running: boolean;
  since: string;
  until: string;
  last_run?: { since: string; until?: string };
  counts: { answered: number; finished: number; published: number; needs_you: number };
  activity: DigestEntry[];
  total: number;
}

const id = encodeURIComponent;
/** A model name in a path: "hf.co/user/repo:tag" keeps its slashes. */
const modelPath = (name: string) => name.split("/").map(id).join("/");

export const api = {
  check: () => call<Identity>("GET", "/api/v1/auth/check"),
  signIn: (token: string) => call<void>("POST", "/api/v1/auth/local", { token }),
  signOut: () => call<void>("POST", "/api/v1/auth/logout"),
  pair: (code: string, name: string) => call<Device>("POST", "/api/v1/pair", { code, name }),
  pairCode: (base?: string, role: DeviceRole = "full") =>
    call<PairCode>("POST", "/api/v1/pair/code", base ? { base, role } : { role }),
  devices: () => call<{ devices: Device[]; current?: string }>("GET", "/api/v1/devices"),
  setDeviceRole: (d: string, role: DeviceRole) => call<void>("PATCH", `/api/v1/devices/${id(d)}`, { role }),
  revokeDevice: (d: string) => call<void>("DELETE", `/api/v1/devices/${id(d)}`),

  sessions: (stats = false) => call<Session[]>("GET", `/api/v1/sessions${stats ? "?stats=1" : ""}`),
  projects: () => call<Project[]>("GET", "/api/v1/projects"),
  renameProject: (p: string, name: string) => call<Project>("PATCH", `/api/v1/projects/${id(p)}`, { name }),
  removeProject: (p: string) => call<void>("DELETE", `/api/v1/projects/${id(p)}`),
  /** Brings the project's folder up to its remote. A big repository takes minutes. */
  updateProject: (p: string, diverged?: "merge" | "remote") =>
    call<ProjectUpdate>("POST", `/api/v1/projects/${id(p)}/update`, { diverged }, 16 * 60_000),
  addProject: (path: string, name?: string) => call<Project>("POST", "/api/v1/projects", { path, name: name ?? "" }),
  githubRepos: (account: string, refresh = false) =>
    call<{ repos: GitHubRepo[] }>(
      "GET",
      `/api/v1/github/repos?account=${encodeURIComponent(account)}${refresh ? "&refresh=1" : ""}`,
      undefined,
      150_000,
    ),
  /** Who a new repository can belong to: the account, then its organizations. */
  githubOwners: (account: string) =>
    call<{ owners: string[] }>(
      "GET",
      `/api/v1/github/owners?account=${encodeURIComponent(account)}`,
      undefined,
      90_000,
    ),
  /** Creates a repository on GitHub and makes it a project. owner "": the account's own. */
  createRepo: (repo: { name: string; owner: string; account: string; private: boolean; description: string }) =>
    call<{ project: Project; repo: GitHubRepo }>("POST", "/api/v1/github/repos", repo, 5.5 * 60_000),
  setGitHubDefault: (account: string) => call<void>("PUT", "/api/v1/github/default", { account }),
  /** The GitHub account of one project ("": the default one). */
  setProjectGitHub: (project: string, account: string) =>
    call<void>("PUT", `/api/v1/projects/${encodeURIComponent(project)}/github`, { account }),
  /** Clones owner/name (once) and makes it a project. A big repository takes minutes. */
  cloneRepo: (repo: string, account?: string) =>
    call<Project>("POST", "/api/v1/github/clone", { repo, account }, 11 * 60_000),
  /** model: the local model of a "local" session (local AI, beta). A local model is readied first, which can take a while. */
  createSession: (project: string, cli: CLI, name?: string, model?: string) =>
    call<{ session: Session }>(
      "POST",
      "/api/v1/sessions",
      { project, cli, name: name || undefined, model: model || undefined },
      model ? 3 * 60_000 : undefined,
    ),
  /** Allow or deny the permission prompt a session waits on. */
  answer: (s: string, allow: boolean) => call<void>("POST", `/api/v1/sessions/${id(s)}/answer`, { allow }),
  changes: (s: string) => call<Changes>("GET", `/api/v1/sessions/${id(s)}/changes`),
  action: (s: string, action: "pause" | "resume" | "stop" | "start") =>
    call<Session>("POST", `/api/v1/sessions/${id(s)}/${action}`),
  remove: (s: string, mode: DeleteMode) => call<void>("DELETE", `/api/v1/sessions/${id(s)}?mode=${mode}`),
  /** The Gunter tab (lib/gunter.ts). */
  gunter: () => call<GunterStatus>("GET", "/api/v1/gunter"),
  installGunter: () => call<GunterStatus>("POST", "/api/v1/gunter/install"),
  cancelGunter: () => call<GunterStatus>("DELETE", "/api/v1/gunter/install"),
  removeGunter: (deleteData: boolean) => call<GunterStatus>("DELETE", `/api/v1/gunter${deleteData ? "?data=1" : ""}`),
  setGunterEnabled: (on: boolean) => call<GunterStatus>("PUT", "/api/v1/gunter/enabled", { on }),
  restartGunter: () => call<GunterStatus>("POST", "/api/v1/gunter/restart", undefined, 120_000),
  setGunterProject: (p: string, mode: GunterMode) =>
    call<GunterStatus>("PUT", `/api/v1/gunter/projects/${id(p)}`, { mode }, 120_000),
  putGunterServer: (
    name: string,
    s: { upstream?: string; command?: string[]; token?: string; clear_token?: boolean },
  ) => call<GunterStatus>("PUT", `/api/v1/gunter/servers/${id(name)}`, s, 120_000),
  deleteGunterServer: (name: string) => call<GunterStatus>("DELETE", `/api/v1/gunter/servers/${id(name)}`),
  setGunterFixCLI: (cli: string) => call<GunterStatus>("PUT", "/api/v1/gunter/fix-cli", { cli }),
  gunterFixes: () => call<{ fixes: GunterFix[] | null }>("GET", "/api/v1/gunter/fixes"),
  gunterFixDiff: (job: string) =>
    call<{ diff: string; truncated: boolean }>("GET", `/api/v1/gunter/fixes/${id(job)}/diff`),
  retestGunterFix: (job: string) =>
    call<GunterFix>("POST", `/api/v1/gunter/fixes/${id(job)}/retest`, undefined, 300_000),
  /** Merges or opens a pull request: only after the person confirmed it. */
  approveGunterFix: (job: string, how: "merge" | "pr") =>
    call<GunterFix>("POST", `/api/v1/gunter/fixes/${id(job)}/approve`, { how, confirm: true }, 180_000),
  rejectGunterFix: (job: string, note: string) =>
    call<GunterFix>("POST", `/api/v1/gunter/fixes/${id(job)}/reject`, { note }),
  /** One of Gunter's own admin calls the tab may make (internal/api/gunter.go). */
  gunterAdmin: <T>(method: "GET" | "POST", path: string, q: Record<string, string> = {}, body?: unknown) => {
    const qs = new URLSearchParams(q).toString();
    return call<T>(
      method,
      `/api/v1/gunter/admin/${path.split("/").map(id).join("/")}${qs ? "?" + qs : ""}`,
      method === "POST" ? (body ?? {}) : undefined,
      300_000,
    );
  },
  /** The Vicent tab (lib/vicent.ts). check: look for a new release now. */
  vicent: (check = false) => call<VicentStatus>("GET", `/api/v1/vicent${check ? "?check=1" : ""}`),
  installVicent: () => call<VicentStatus>("POST", "/api/v1/vicent/install"),
  cancelVicent: () => call<VicentStatus>("DELETE", "/api/v1/vicent/install"),
  startVicent: () => call<VicentStatus>("POST", "/api/v1/vicent/start"),
  restartVicent: () => call<VicentStatus>("POST", "/api/v1/vicent/restart"),
  /** A one-minute link that opens Vicent at path, for this device. */
  vicentLink: (path: string) => call<{ url: string }>("POST", "/api/v1/vicent/link", { path }),
  removeVicent: (data: "keep" | "delete") => call<VicentStatus>("DELETE", `/api/v1/vicent?data=${data}`),
  setVicentHidden: (hidden: boolean) => call<VicentStatus>("PUT", "/api/v1/vicent/menu", { hidden }),
  /** The bridge between a session and Vicent (lib/bridge.ts). Errors carry a code in their body. */
  bridgeOpen: (o: BridgeOpen) => call<BridgeOpened>("POST", "/api/v1/vicent/bridge/open", o, 300_000),
  bridgeReviews: () => call<{ reviews: ReviewNote[] }>("GET", "/api/v1/vicent/bridge"),
  bridgeInfo: (p: string) => call<BridgeInfo>("GET", `/api/v1/vicent/bridge/${id(p)}`),
  /** start: resume the session first when it is paused or stopped. */
  bridgeReview: (p: string, start = false) =>
    call<BridgeReview>("POST", `/api/v1/vicent/bridge/${id(p)}/review${start ? "?start=1" : ""}`, undefined, 300_000),
  bridgeAccept: (p: string, head: string, start = false) =>
    call<BridgeResult>("POST", `/api/v1/vicent/bridge/${id(p)}/accept${start ? "?start=1" : ""}`, { head }, 180_000),
  bridgeDismiss: (p: string) => call<void>("POST", `/api/v1/vicent/bridge/${id(p)}/dismiss`),
  bridgeUndo: (p: string, start = false) =>
    call<BridgeResult>("POST", `/api/v1/vicent/bridge/${id(p)}/undo${start ? "?start=1" : ""}`, undefined, 180_000),
  bridgeAgent: (p: string) => call<void>("POST", `/api/v1/vicent/bridge/${id(p)}/agent`),
  bridgeSettings: (p: string, use: boolean) => call<void>("POST", `/api/v1/vicent/bridge/${id(p)}/settings`, { use }),
  bridgeSettingsFiles: (p: string) => call<{ files: SettingsFile[] }>("GET", `/api/v1/vicent/bridge/${id(p)}/settings`),
  bridgeStartServer: (p: string) => call<void>("POST", `/api/v1/vicent/bridge/${id(p)}/start-server`),
  references: (p: string) =>
    call<{ references: VicentReference[] }>("GET", `/api/v1/vicent/bridge/${id(p)}/references`),
  addReference: (p: string, s: ReferenceSource) =>
    call<VicentReference>("POST", `/api/v1/vicent/bridge/${id(p)}/references`, s, 300_000),
  refreshReference: (p: string, ref: string) =>
    call<VicentReference>("POST", `/api/v1/vicent/bridge/${id(p)}/references/${id(ref)}/refresh`, undefined, 300_000),
  removeReference: (p: string, ref: string) =>
    call<void>("DELETE", `/api/v1/vicent/bridge/${id(p)}/references/${id(ref)}`),
  /** The session's web server ports, or why there is no preview. */
  preview: (s: string) => call<PreviewInfo>("GET", `/api/v1/sessions/${id(s)}/preview`),
  /** A one-minute link that opens port in the preview, for this device. */
  openPreview: (s: string, port: number, path = "/") =>
    call<{ url: string }>("POST", `/api/v1/sessions/${id(s)}/preview`, { port, path }),
  /** Types text into the session's CLI (a paste); enter submits it. */
  sendInput: (s: string, text: string, enter = true) =>
    call<void>("POST", `/api/v1/sessions/${id(s)}/input`, { text, enter }, 45_000),
  shells: (s: string) => call<{ shells: string[]; max: number }>("GET", `/api/v1/sessions/${id(s)}/shells`),
  openShell: (s: string) => call<{ id: string }>("POST", `/api/v1/sessions/${id(s)}/shells`),
  closeShell: (s: string, shell: string) =>
    call<void>("DELETE", `/api/v1/sessions/${id(s)}/shells/${encodeURIComponent(shell)}`),
  restore: (s: string) => call<Session>("POST", `/api/v1/sessions/${id(s)}/restore`),
  trash: () => call<Session[]>("GET", "/api/v1/trash"),
  emptyTrash: () => call<{ purged: string[] }>("DELETE", "/api/v1/trash"),
  storage: () => call<Usage>("GET", "/api/v1/storage"),
  dropSpares: () => call<{ dropped: number }>("DELETE", "/api/v1/spares"),

  folders: () => call<Folder[]>("GET", "/api/v1/folders"),
  addFolder: (name: string, parent = "") => call<Folder>("POST", "/api/v1/folders", { name, parent_id: parent }),
  renameFolder: (f: Folder, name: string) =>
    call<void>("PATCH", `/api/v1/folders/${id(f.id)}`, { name, position: f.position }),
  deleteFolder: (f: string) => call<void>("DELETE", `/api/v1/folders/${id(f)}`),
  moveSession: (s: string, folder: string) =>
    call<Session>("PUT", `/api/v1/sessions/${id(s)}/folder`, { folder_id: folder }),
  moveProject: (p: string, folder: string) =>
    call<Project>("PUT", `/api/v1/projects/${id(p)}/folder`, { folder_id: folder }),

  settings: () => call<Settings>("GET", "/api/v1/settings"),
  update: () => call<UpdateState>("GET", "/api/v1/update"),
  checkUpdate: () => call<UpdateState>("POST", "/api/v1/update/check", undefined, 150_000),
  applyUpdate: () => call<UpdateState>("POST", "/api/v1/update"),
  setTrash: (trash: TrashSettings) => call<Settings>("PATCH", "/api/v1/settings", { trash }),
  setFullAccess: (full_access: boolean) => call<Settings>("PATCH", "/api/v1/settings", { full_access }),
  setHostSetup: (host_setup: boolean) => call<Settings>("PATCH", "/api/v1/settings", { host_setup }),
  setPreviewViewers: (preview_viewers: boolean) => call<Settings>("PATCH", "/api/v1/settings", { preview_viewers }),
  setAutoUpdate: (auto_update: boolean) => call<Settings>("PATCH", "/api/v1/settings", { auto_update }),
  network: () => call<NetStatus>("GET", "/api/v1/network"),
  setNetwork: (c: NetChange) => call<NetStatus>("PATCH", "/api/v1/network", c),
  tailscaleLogout: () => call<NetStatus>("POST", "/api/v1/network/tailscale/logout"),
  accounts: () => call<Account[]>("GET", "/api/v1/accounts"),
  connectAccount: (a: AccountID, method: AccountMethod, secret: string) =>
    call<Account>("PUT", `/api/v1/accounts/${a}`, { method, secret }, 20_000),
  disconnectAccount: (a: string) => call<void>("DELETE", `/api/v1/accounts/${a}`),
  setAccountModel: (a: AccountID, model: string) => call<Account>("PUT", `/api/v1/accounts/${a}/model`, { model }),
  agent: () => call<AgentInfo>("GET", "/api/v1/agent"),
  setAutonomy: (mode: Autonomy) => call<AgentInfo>("PUT", "/api/v1/agent", { mode }),
  setDefaultPush: (project: string, allow: boolean) =>
    call<AgentInfo>("PUT", `/api/v1/projects/${id(project)}/default-push`, { allow }),
  setProjectRule: (project: string, rule: ProjectRule) =>
    call<AgentInfo>("PUT", `/api/v1/projects/${id(project)}/agent-rule`, rule),
  askBrine: (cli?: CLI) => call<Session>("POST", "/api/v1/agent/ask", cli ? { cli } : {}),
  approvals: (status = "pending") => call<Approval[]>("GET", `/api/v1/approvals?status=${status}`),
  decide: (a: string, approve: boolean) => call<Approval>("POST", `/api/v1/approvals/${id(a)}`, { approve }),
  mcpRequests: () => call<{ requests: MCPRequest[] }>("GET", "/api/v1/mcp/requests").then((r) => r.requests),
  /** The number the person picked (0 denies). */
  answerMCP: (request: string, number: number) =>
    call<{ approved: boolean }>("POST", `/api/v1/mcp/requests/${id(request)}`, { number }),
  mcpConnections: () => call<{ enabled: boolean; connections: MCPConnection[] }>("GET", "/api/v1/mcp/connections"),
  removeMCPConnection: (c: string) => call<void>("DELETE", `/api/v1/mcp/connections/${id(c)}`),
  audit: (before = 0) => call<AuditEntry[]>("GET", `/api/v1/audit?before=${before}`),
  plan: () => call<{ plan: Plan | null }>("GET", "/api/v1/plan"),
  setPlan: (title: string, steps: StepIn[]) => call<{ plan: Plan }>("PUT", "/api/v1/plan", { title, steps }),
  markStep: (n: number, state: StepState) => call<PlanStep>("PATCH", `/api/v1/plan/steps/${n}`, { state }),
  clearPlan: () => call<void>("DELETE", "/api/v1/plan"),
  digest: () => call<Digest>("GET", "/api/v1/agent/digest"),
  /** Puts a session's files back to before an automatic answer. */
  undo: (entry: number) => call<AuditEntry>("POST", `/api/v1/audit/${entry}/undo`, undefined, 3 * 60_000),
  /** The CLI's screen with up to lines of scrollback, as plain text (the terminal's search). */
  output: (s: string, lines = 20000) =>
    call<{ text: string }>("GET", `/api/v1/sessions/${id(s)}/screen?lines=${lines}`, undefined, 20_000),
  takeOver: (s: string, on: boolean) =>
    call<{ taken_over: boolean }>("POST", `/api/v1/sessions/${id(s)}/takeover`, { on }),
  publish: (s: string, to?: string) =>
    call<{ result: string }>("POST", `/api/v1/sessions/${id(s)}/publish`, to ? { to } : {}),
  /** The pull request opened from a session (url ""), with a suggested title and body when asked. */
  pullRequest: (s: string, draft = false) =>
    call<{ url: string; title?: string; body?: string }>(
      "GET",
      `/api/v1/sessions/${id(s)}/pr${draft ? "?draft=1" : ""}`,
    ),
  /** Pushes the session's branch and opens a pull request for it. */
  openPullRequest: (s: string, pr: { title: string; body: string; draft: boolean }) =>
    call<{ url: string }>("POST", `/api/v1/sessions/${id(s)}/pr`, pr, 5 * 60_000),
  tasks: () => call<{ tasks: Task[]; push_default: Record<string, boolean> }>("GET", "/api/v1/tasks"),
  task: (t: string) => call<Task>("GET", `/api/v1/tasks/${id(t)}`),
  createTask: (t: NewTask) => call<Task>("POST", "/api/v1/tasks", t),
  taskDiff: (t: string) => call<Diff>("GET", `/api/v1/tasks/${id(t)}/diff`, undefined, 90_000),
  /** Commits leftovers, pushes and opens a pull request (or pushes to the default branch). */
  approveTask: (t: string, how?: "merge" | "pr") =>
    call<Task>("POST", `/api/v1/tasks/${id(t)}/approve`, how ? { how } : undefined, 6 * 60_000),
  /** Where approving a task of the project sends the work (see Task.publish). */
  projectPublish: (project: string) =>
    call<{ publish: "github" | "local" }>("GET", `/api/v1/projects/${id(project)}/publish`),
  askTaskChanges: (t: string, text: string) => call<Task>("POST", `/api/v1/tasks/${id(t)}/changes`, { text }),
  discardTask: (t: string) => call<Task>("POST", `/api/v1/tasks/${id(t)}/discard`),
  /** "Push straight to the default branch" for a project's tasks. */
  setTaskPush: (project: string, on: boolean) =>
    call<{ on: boolean }>("PUT", `/api/v1/projects/${id(project)}/task-push`, { on }),
  /** query: memoryQuery() without q. */
  memories: (query: string) => call<{ memories: Memory[] | null }>("GET", `/api/v1/memory?${query}`),
  /** query: memoryQuery() with q. */
  searchMemory: (query: string) => call<{ results: Hit[] | null }>("GET", `/api/v1/memory?${query}`),
  memory: (m: string) => call<MemoryDetail>("GET", `/api/v1/memory/${id(m)}`),
  addMemory: (m: NewMemory) => call<Written>("POST", "/api/v1/memory", m),
  editMemory: (m: string, patch: MemoryPatch) => call<Memory>("PATCH", `/api/v1/memory/${id(m)}`, patch),
  forgetMemory: (m: string) => call<void>("DELETE", `/api/v1/memory/${id(m)}`),
  /** Deletes a project's memories (or all of them), leaving no trace in the file. */
  forgetMemories: (scope: { project: string } | { all: true }) =>
    call<{ forgotten: number }>(
      "DELETE",
      "all" in scope ? "/api/v1/memory?all=true" : `/api/v1/memory?project=${id(scope.project)}`,
      { confirm: "forget" },
      2 * 60_000,
    ),
  memoryStatus: () => call<{ enabled: boolean; brief: boolean; status: MemoryStatus }>("GET", "/api/v1/memory/status"),
  memoryBrief: (project: string) => call<MemoryBrief>("GET", `/api/v1/memory/brief?project=${id(project)}`),
  setMemory: (memory: MemorySettingsPatch) => call<Settings>("PATCH", "/api/v1/settings", { memory }),
  setWatch: (watch: Partial<WatchSettings>) => call<Settings>("PATCH", "/api/v1/settings", { watch }),
  watch: () => call<WatchStatus>("GET", "/api/v1/watch"),
  localAI: () => call<LocalAIStatus>("GET", "/api/v1/local-ai"),
  pullLocalModel: (name: string) => call<ModelPull>("POST", "/api/v1/local-ai/models", { name }),
  removeLocalModel: (name: string) => call<void>("DELETE", `/api/v1/local-ai/models/${modelPath(name)}`),
  localPulls: () => call<ModelPull[]>("GET", "/api/v1/local-ai/pulls"),
  /** Stops a waiting or running download, or clears a finished one. */
  cancelLocalPull: (name: string) => call<ModelPull>("DELETE", `/api/v1/local-ai/pulls/${modelPath(name)}`),
  localOther: () => call<OtherRuntime>("GET", "/api/v1/local-ai/other"),
  /** "" removes the server. */
  setLocalOther: (url: string) => call<{ url: string }>("PATCH", "/api/v1/local-ai/other", { url }),
  localSessionModels: () => call<SessionModels>("GET", "/api/v1/local-ai/session-models"),
  localCatalog: () => call<LocalCatalog>("GET", "/api/v1/local-ai/catalog"),
  /** The hardware detection; refresh detects again (nvidia-smi and friends). */
  localHardware: (refresh = false) =>
    call<HardwareReport>("GET", `/api/v1/local-ai/hardware${refresh ? "?refresh=1" : ""}`, undefined, 30_000),
  localFit: (name: string) => call<FitView>("POST", "/api/v1/local-ai/fit", { name }, 45_000),
  setLocalAI: (url: string) => call<{ url: string }>("PATCH", "/api/v1/local-ai/settings", { url }),
  checkWatch: () => call<{ updates: RepoUpdate[]; status: WatchStatus }>("POST", "/api/v1/watch/check"),
  pushKey: () => call<{ key: string; available: boolean }>("GET", "/api/v1/push/key"),
  pushSubscribe: (sub: PushKeys, mutes: string[]) => call<void>("POST", "/api/v1/push/subscribe", { ...sub, mutes }),
  pushMutes: (endpoint: string, mutes: string[]) => call<void>("PUT", "/api/v1/push/mutes", { endpoint, mutes }),
  pushUnsubscribe: (endpoint: string) => call<void>("POST", "/api/v1/push/unsubscribe", { endpoint }),
  pushTest: (endpoint: string) => call<void>("POST", "/api/v1/push/test", { endpoint }),
  saltbe: () => call<SaltbeStatus>("GET", "/api/v1/saltbe"),
  /** A link to open on the computer running Brine, or (elsewhere, or when asked) a code to confirm on Saltbe. */
  saltbeSignIn: (device = false) =>
    call<{ url?: string; device?: SaltbeDevice }>("POST", "/api/v1/saltbe/sign-in", { device }),
  saltbeCancel: () => call<void>("DELETE", "/api/v1/saltbe/sign-in"),
  saltbeSignOut: () => call<void>("POST", "/api/v1/saltbe/sign-out"),
  chip: () => call<ChipStatus>("GET", "/api/v1/chip"),
  /** sign_in: the Saltbe sign-in must be done again to grant Chip. */
  setChip: (on: boolean) => call<{ status: ChipStatus; sign_in: boolean }>("PUT", "/api/v1/chip", { on }),
  /** A frame of Chip's screens; refusals carry state (off, sign-in, no-chip, unreachable). */
  chipEmbed: () => call<ChipEmbed>("POST", "/api/v1/chip/embed", {}),
  cloudflareTest: () =>
    call<{ ok: boolean; protected: boolean; detail: string }>("POST", "/api/v1/network/cloudflare/test"),
};

/** ws(s):// URL on the current origin. */
export function wsURL(path: string, loc: Pick<Location, "protocol" | "host"> = window.location): string {
  return `${loc.protocol === "https:" ? "wss" : "ws"}://${loc.host}${path}`;
}
