import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type CSSProperties,
} from "react";
import { cn } from "../brand";
import { api, ApiError } from "../lib/api";
import { navigate, usePath, type Route } from "../lib/router";
import { formatBytes } from "../lib/sessions";
import { FRAME_SANDBOX, readFrameMessage } from "../lib/preview";
import {
  keepsFrame,
  pathFromLocation,
  readVicentMessage,
  refreshVicent,
  routeFor,
  routeMessage,
  useVicent,
  vicent,
  vicentMessage,
  type VicentStatus,
} from "../lib/vicent";
import { bridge, readConnectMessage, readPickRepoMessage, readSendMessage, readSettingsMessage } from "../lib/bridge";
import { ProjectBar, SettingsSheet } from "./bridge";
import { Icon } from "./icons";
import { ReferencePicker } from "./references";
import { ConfirmSheet } from "./dialogs";
import { AppShell, PageTitle } from "./shell";
import { Switch } from "./status";

// ---------- where the frame goes
//
// Vicent's frame lives above the pages, at the App's level: switching tabs
// hides it and coming back shows it as it was, without loading it again. The
// Vicent page only marks out its place (the slot); the frame follows it.

let slot: HTMLElement | null = null;
const slotListeners = new Set<() => void>();
function setSlot(el: HTMLElement | null) {
  slot = el;
  slotListeners.forEach((l) => l());
}
function useSlot(): HTMLElement | null {
  return useSyncExternalStore(
    (l) => {
      slotListeners.add(l);
      return () => slotListeners.delete(l);
    },
    () => slot,
  );
}

/** Where Vicent was last, so the menu brings you back there. */
let lastPath = "/";

type Rect = { top: number; left: number; width: number; height: number };

/** The slot's place on the screen, followed as the layout or the phone's keyboard moves it. */
function useRect(el: HTMLElement | null): Rect | null {
  const [r, setR] = useState<Rect | null>(null);
  useLayoutEffect(() => {
    if (!el) return;
    const on = () => {
      const b = el.getBoundingClientRect();
      setR((p) =>
        p && p.top === b.top && p.left === b.left && p.width === b.width && p.height === b.height
          ? p
          : { top: b.top, left: b.left, width: b.width, height: b.height },
      );
    };
    on();
    const ro = new ResizeObserver(on);
    ro.observe(el);
    window.addEventListener("resize", on);
    window.visualViewport?.addEventListener("resize", on);
    window.visualViewport?.addEventListener("scroll", on);
    return () => {
      ro.disconnect();
      window.removeEventListener("resize", on);
      window.visualViewport?.removeEventListener("resize", on);
      window.visualViewport?.removeEventListener("scroll", on);
    };
  }, [el]);
  return r;
}

/** On a phone, the height above the keyboard while it is open (iOS ignores interactive-widget). */
function useKeyboardHeight(): number | null {
  const [h, setH] = useState<number | null>(null);
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const on = () => {
      const open = vv.height < window.innerHeight - 80;
      setH(open ? Math.round(vv.height) : null);
      if (open) window.scrollTo(0, 0);
    };
    on();
    vv.addEventListener("resize", on);
    return () => vv.removeEventListener("resize", on);
  }, []);
  return h;
}

/** States in which the frame shows (a paused Vicent comes back as it is asked for pages). */
const FRAME_STATES = new Set(["ready", "paused", "resuming", "off"]);

/** Vicent's frame, kept for the whole visit once opened. */
export function VicentHost({ route }: { route: Route }) {
  const st = useVicent();
  const s = st && st !== "off" ? st : null;
  const active = route.name === "vicent";
  const el = useSlot();
  const rect = useRect(active ? el : null);
  const [src, setSrc] = useState<string | null>(null);
  const [loaded, setLoaded] = useState(false);
  // Vicent asked for a repository to give a project: Brine's picker.
  const [pick, setPick] = useState<string | null>(null);
  // Vicent asked about the app's settings again.
  const [askSettings, setAskSettings] = useState<string | null>(null);
  const [linkErr, setLinkErr] = useState<string | null>(null);
  const frame = useRef<HTMLIFrameElement>(null);
  /** Where Vicent is now, as it last said. */
  const at = useRef("/");
  const lastRect = useRef<Rect | null>(null);
  if (rect) lastRect.current = rect;
  const pathname = usePath();
  const usable = !!s && s.installed && !s.blocked;
  const state = s?.state;

  // Opening the tab wakes Vicent (or starts it the first time): once per
  // visit to the tab, so a failure waits for the person's "Try again".
  const stateNow = useRef(state);
  stateNow.current = state;
  useEffect(() => {
    if (!active || !usable) return;
    if (stateNow.current !== "ready") void vicent.start().catch(() => {});
  }, [active, usable]);

  // A link for the frame, once, when Vicent first answers.
  const relink = useCallback((path: string) => {
    api
      .vicentLink(path)
      .then(({ url }) => {
        setLinkErr(null);
        setLoaded(false);
        setSrc(url);
      })
      .catch((e: unknown) => {
        setLinkErr(e instanceof ApiError ? e.message : "link");
        void refreshVicent();
      });
  }, []);
  useEffect(() => {
    if (!active || !usable || state !== "ready" || src) return;
    at.current = lastPath = pathFromLocation(location.pathname, location.search);
    relink(at.current);
  }, [active, usable, state, src, relink]);

  // Removed, this device lost access, or Vicent fell or is starting again:
  // the frame goes, and a new one opens once it is ready (the old page lost
  // its connections). A pause keeps the same Vicent, and the frame.
  useEffect(() => {
    if (src && (!usable || !keepsFrame(state))) {
      setSrc(null);
      setLoaded(false);
    }
  }, [usable, state, src]);

  const origin = src ? new URL(src).origin : null;

  // Vicent says where it is; Brine's own pages in the frame say a link expired.
  useEffect(() => {
    const on = (e: MessageEvent) => {
      // Connect an account: Settings at that CLI; the frame stays, so coming
      // back finds Vicent where it was.
      const cli = readConnectMessage(e, origin, frame.current?.contentWindow ?? null);
      if (cli) {
        navigate(`/settings/accounts#${cli}`);
        return;
      }
      const again = readSettingsMessage(e, origin, frame.current?.contentWindow ?? null);
      if (again) {
        setAskSettings(again);
        return;
      }
      const repo = readPickRepoMessage(e, origin, frame.current?.contentWindow ?? null);
      if (repo) {
        setPick(repo);
        return;
      }
      const send = readSendMessage(e, origin, frame.current?.contentWindow ?? null);
      if (send) {
        // "Send to Brine": the review, before anything enters the session.
        bridge.show(send, true);
        return;
      }
      const m = readVicentMessage(e, origin, frame.current?.contentWindow ?? null);
      if (m?.kind === "route") {
        at.current = m.path;
        lastPath = m.path;
        if (route.name === "vicent" && routeFor(m.path) !== location.pathname + location.search)
          navigate(routeFor(m.path), true); // tells the bar (ProjectBar) too
        return;
      }
      if (m?.kind === "ready") {
        setLoaded(true);
        return;
      }
      const b = readFrameMessage(e, src);
      if (b?.state === "expired") relink(at.current);
    };
    window.addEventListener("message", on);
    return () => window.removeEventListener("message", on);
  }, [origin, src, route.name, relink]);

  // Accepted changes: Vicent hears of it, on the frame's own origin only.
  useEffect(() => {
    if (!origin) return;
    bridge.setReply((msg) => frame.current?.contentWindow?.postMessage(msg, origin));
    return () => bridge.setReply(null);
  }, [origin]);

  // Brine's address changed (back, forward, a link): Vicent goes there.
  useEffect(() => {
    if (!active || !loaded || !origin) return;
    const want = pathFromLocation(pathname, location.search);
    if (want === at.current) return;
    at.current = want;
    lastPath = want;
    frame.current?.contentWindow?.postMessage(routeMessage(want), origin);
  }, [active, loaded, origin, pathname]);

  if (!src) return null;
  const show = active && !!state && FRAME_STATES.has(state) && !!rect;
  const r = rect ?? lastRect.current;
  const style: CSSProperties = {
    position: "fixed",
    top: r?.top ?? 0,
    left: r?.left ?? 0,
    width: r?.width ?? 0,
    height: r?.height ?? 0,
    visibility: show ? "visible" : "hidden",
    opacity: show && loaded ? 1 : 0,
    pointerEvents: show ? "auto" : "none",
    zIndex: 5,
  };
  return (
    <>
      <iframe
        ref={frame}
        src={src}
        title="Vicent"
        sandbox={FRAME_SANDBOX}
        referrerPolicy="no-referrer"
        allow="clipboard-read; clipboard-write; fullscreen; web-share"
        aria-hidden={!show}
        tabIndex={show ? 0 : -1}
        onLoad={() => setLoaded(true)}
        className={cn("vicent-frame border-0 bg-[var(--term-bg)] lg:rounded-[14px]", linkErr && "hidden")}
        style={style}
      />
      {pick ? <ReferencePicker project={pick} onClose={() => setPick(null)} /> : null}
      {askSettings ? <SettingsSheet project={askSettings} onClose={() => setAskSettings(null)} /> : null}
    </>
  );
}

// ---------- the menu

export function VicentNav({ current, go }: { current: boolean; go: (path: string) => void }) {
  const st = useVicent();
  if (!st || st === "off" || st.hidden) return null;
  return (
    <button
      type="button"
      className="nav"
      aria-current={current ? "page" : undefined}
      onClick={() => go(current ? "/vicent" : routeFor(lastPath))}
    >
      <Icon name="vicent" />
      <span className="trunc">Vicent</span>
    </button>
  );
}

// ---------- the page

export function VicentPage({ route, onError }: { route: Route; onError: (m: string) => void }) {
  const st = useVicent();
  const height = useKeyboardHeight();
  const ref = useCallback((el: HTMLDivElement | null) => setSlot(el), []);
  const s = st && st !== "off" ? st : null;
  const title = <PageTitle>Vicent</PageTitle>;

  let body;
  if (st === null) body = <div className="m-3 card h-60 animate-pulse opacity-60 lg:m-0" />;
  else if (st === "off")
    body = (
      <Notice
        title="Vicent is off in this Brine"
        text="This Brine was started without the Vicent tab (brine up --vicent-ports off)."
      />
    );
  else if (!s!.installed) body = <VicentIntro s={s!} onError={onError} />;
  else body = <Frame s={s!} slotRef={ref} onError={onError} />;

  return (
    <AppShell route={route} title={title} onError={onError} bare height={height}>
      {body}
    </AppShell>
  );
}

/** Where the frame goes, and what shows while it cannot. */
function Frame({
  s,
  slotRef,
  onError,
}: {
  s: VicentStatus;
  slotRef: (el: HTMLDivElement | null) => void;
  onError: (m: string) => void;
}) {
  const state = s.blocked ?? s.state;
  const m = vicentMessage(state);
  const showFrame = !s.blocked && FRAME_STATES.has(s.state);
  return (
    <div className="relative flex min-h-0 flex-1 flex-col lg:pb-0">
      <ProjectBar onError={onError} />
      <div ref={slotRef} className="vicent-slot min-h-0 flex-1 bg-[var(--term-bg)] lg:rounded-[14px]" />
      {!showFrame || s.state !== "ready" ? (
        <Notice title={m.title} text={m.text} wait={m.wait} faint={showFrame}>
          {m.action === "accounts" ? (
            <button type="button" className="btn primary" onClick={() => navigate("/settings/accounts")}>
              <Icon name="user" size={14} /> Open Accounts
            </button>
          ) : m.action === "restart" && s.can_manage ? (
            <button
              type="button"
              className="btn primary"
              onClick={() => void vicent.restart().catch((e: Error) => onError(e.message))}
            >
              <Icon name="refresh" size={14} /> Restart Vicent
            </button>
          ) : m.action === "retry" && s.can_manage ? (
            <button
              type="button"
              className="btn"
              onClick={() => void vicent.start().catch((e: Error) => onError(e.message))}
            >
              <Icon name="refresh" size={14} /> Try again
            </button>
          ) : null}
          {state === "failed" && s.message ? <p className="sub max-w-md font-mono text-[11px]">{s.message}</p> : null}
        </Notice>
      ) : null}
    </div>
  );
}

function Notice({
  title,
  text,
  wait,
  faint,
  children,
}: {
  title: string;
  text: string;
  wait?: boolean;
  faint?: boolean;
  children?: React.ReactNode;
}) {
  return (
    <div
      role="status"
      className={cn(
        "absolute inset-0 flex flex-col items-center justify-center gap-3 p-6 text-center",
        faint && "pointer-events-none",
      )}
    >
      {wait ? <span className="live-dot" aria-hidden /> : null}
      {title ? <p className="h3 text-[15px]">{title}</p> : null}
      {text ? <p className="max-w-md text-[13px] text-[var(--t2)]">{text}</p> : null}
      {children}
    </div>
  );
}

// ---------- before it is installed

function VicentIntro({ s, onError }: { s: VicentStatus; onError: (m: string) => void }) {
  const [busy, setBusy] = useState(false);
  const install = () => {
    setBusy(true);
    vicent
      .install()
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  const job = s.install;
  const running = s.state === "installing" && job;
  const size = s.release_size ? formatBytes(s.release_size) : null;
  return (
    <div className="scroll px-3 pb-24 lg:px-6 lg:pb-8">
      <div className="vicent-intro mx-auto flex max-w-[720px] flex-col gap-4 pt-4 sm:gap-6 lg:pt-10">
        <header className="flex items-center gap-3.5 sm:gap-4">
          <VicentLogo className="size-14 shrink-0 sm:size-[72px]" />
          <div className="min-w-0">
            <h2 className="h1 text-[24px] lg:text-[28px]">Vicent</h2>
            <p className="sub">A creative copilot for screens, photos and video</p>
          </div>
        </header>
        <p className="text-[14.5px] leading-relaxed text-[var(--t1)]">
          Tell Vicent what you want, or click the part to change. It runs right here in Brine, next to your sessions.
        </p>

        <Showcase />

        {running ? (
          <Progress job={job} onCancel={() => void vicent.cancel().catch((e: Error) => onError(e.message))} />
        ) : (
          <div className="flex flex-col items-start gap-2">
            {job?.phase === "failed" ? (
              <p className="text-[13px] text-[var(--t2)]" role="alert">
                The install did not finish, and nothing was changed. You can try again.
                {job.error ? <span className="sub mt-1 block font-mono text-[11px]">{job.error}</span> : null}
              </p>
            ) : null}
            <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
              {s.release === "none" ? (
                <span className="vicent-soon">Coming soon</span>
              ) : !s.can_manage ? (
                <p className="sub">Only this computer or a device with full access can install Vicent.</p>
              ) : (
                <button
                  type="button"
                  className="btn primary lg"
                  disabled={busy || s.release !== "available" || !!s.blocked}
                  onClick={install}
                >
                  <Icon name="arrow-up" size={15} className="rotate-180" />
                  {s.release === "checking"
                    ? "Looking for Vicent…"
                    : job?.phase === "failed"
                      ? "Try again"
                      : "Install Vicent"}
                </button>
              )}
              {s.release === "available" && s.can_manage ? (
                <p className="sub text-[12px]">
                  {size ? `${size} · runs isolated here · remove it anytime` : "Runs isolated here · remove it anytime"}
                </p>
              ) : null}
            </div>
            {s.blocked && s.blocked !== "view-only" && s.release !== "none" ? (
              <p className="sub">{vicentMessage(s.blocked).text}</p>
            ) : null}
          </div>
        )}

        <ul className="grid gap-2 sm:grid-cols-3 sm:gap-2.5" aria-label="What it does">
          <Example
            icon="monitor"
            title="Design screens"
            text="Create screens by talking. Click any element to change its text, color or place, and export to PDF or PowerPoint."
          />
          <Example
            icon="eye"
            title="Edit photos"
            text="Apply presets and adjustments with a live preview, and edit many photos at once."
          />
          <Example
            icon="play"
            title="Polish a video"
            text="Cut the pauses, add captions and titles, give it a color look, and make it 9:16 for reels."
          />
        </ul>

        <section className="card p-4" aria-label="What installing does">
          <p className="label">What installing does</p>
          <ul className="vicent-facts mt-2 grid gap-2 text-[13px] text-[var(--t2)]">
            <li>
              <Icon name="shield" size={15} /> Runs isolated in this Brine: its own container on this computer, like a
              session.
            </li>
            <li>
              <Icon name="user" size={15} /> Uses the accounts connected here. Nothing else to sign in to.
            </li>
            <li>
              <Icon name="cloud" size={15} />
              {size ? `Downloads ${size} from GitHub, once.` : "Downloads Vicent from GitHub, once."}
            </li>
            <li>
              <Icon name="trash" size={15} /> Remove it whenever you like in Settings → Storage, with or without its
              projects.
            </li>
          </ul>
        </section>

        {s.can_manage ? (
          <button
            type="button"
            className="link self-start text-[12px] text-[var(--t3)]"
            onClick={() =>
              void vicent
                .setHidden(true)
                .then(() => navigate("/"))
                .catch((e: Error) => onError(e.message))
            }
          >
            Hide Vicent from the menu
          </button>
        ) : null}
      </div>
    </div>
  );
}

/** Vicent's mark in color, on its own tile. */
export function VicentLogo({ className }: { className?: string }) {
  const id = useId();
  return (
    <svg viewBox="0 0 512 512" className={className} role="img" aria-label="Vicent">
      <defs>
        <radialGradient id={id} cx="35%" cy="28%" r="85%">
          <stop offset="0" stopColor="#3b1530" />
          <stop offset="1" stopColor="#0e0509" />
        </radialGradient>
      </defs>
      <rect width="512" height="512" rx="112.64" fill={`url(#${id})`} />
      <g stroke="#1c0a13" strokeWidth="8.8" strokeLinejoin="round">
        <polygon points="256,120 378.98,191 312.57,229.34 199.43,229.34 133.02,191" fill="#ffd9bd" />
        <polygon points="133.02,191 199.43,229.34 256,327.32 256,404 133.02,333" fill="#fb923c" />
        <polygon points="378.98,191 378.98,333 256,404 256,327.32 312.57,229.34" fill="#f472b6" />
        <polygon points="199.43,229.34 312.57,229.34 256,327.32" fill="#fff7f1" />
      </g>
    </svg>
  );
}

/**
 * The idea in one picture: an app's screen with an element picked out and
 * named, and the request about it next to it. Drawn, not a screenshot; it
 * plays once, and not at all with reduced motion.
 */
function Showcase() {
  return (
    <div className="vicent-show" aria-hidden>
      <div className="vs-app">
        <div className="vs-bar">
          <i />
          <i />
          <i />
        </div>
        <div className="vs-body">
          <b className="vs-line w-[62%]" />
          <b className="vs-line dim w-[44%]" />
          <span className="vs-field" />
          <span className="vs-field" />
          <span className="vs-cta">
            <span className="vs-cta-text">Sign up</span>
            <em className="vs-tag">Button</em>
          </span>
        </div>
      </div>
      <div className="vs-ask">
        <span className="vs-chip">
          <Icon name="cursor" size={11} /> Button
        </span>
        <p className="vs-say">Make it orange, and a bit bigger</p>
        <span className="vs-send">
          <Icon name="arrow-up" size={12} />
        </span>
      </div>
    </div>
  );
}

function Example({ icon, title, text }: { icon: "monitor" | "eye" | "play"; title: string; text: string }) {
  return (
    <li className="card flex gap-3 p-3 sm:flex-col sm:gap-1.5 sm:p-3.5">
      <Icon name={icon} size={18} className="mt-0.5 shrink-0 text-[var(--t2)] sm:mt-0" />
      <div className="min-w-0">
        <p className="h3 text-[13.5px]">{title}</p>
        <p className="sub mt-0.5 text-[12.5px] sm:mt-1.5">{text}</p>
      </div>
    </li>
  );
}

function Progress({ job, onCancel }: { job: NonNullable<VicentStatus["install"]>; onCancel: () => void }) {
  const pct = job.total > 0 ? Math.min(100, Math.round((100 * job.done) / job.total)) : null;
  const text =
    job.phase === "install"
      ? "Installing…"
      : job.total > 0
        ? `Downloading… ${formatBytes(job.done)} of ${formatBytes(job.total)}`
        : job.done > 0
          ? `Downloading… ${formatBytes(job.done)}`
          : "Downloading…";
  return (
    <section className="card flex flex-col gap-3 p-4" aria-label="Installing Vicent">
      <div className="flex items-center gap-3">
        <p className="flex-1 text-[13px] text-[var(--t1)]" role="status">
          {text}
        </p>
        {job.phase === "download" ? (
          <button type="button" className="btn sm" onClick={onCancel}>
            Cancel
          </button>
        ) : null}
      </div>
      <div
        className="vicent-bar"
        role="progressbar"
        aria-label="Install progress"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct ?? undefined}
      >
        <i
          style={{ width: `${job.phase === "install" ? 100 : (pct ?? 8)}%` }}
          className={cn(pct === null && "indef")}
        />
      </div>
      <p className="sub text-[12px]">You can leave this page: the install goes on, and Vicent opens when it is done.</p>
    </section>
  );
}

// ---------- Settings → Storage

/** Vicent's place in Settings → Storage: its size, updates, removal and the menu item. */
export function VicentStorage({ onError }: { onError: (m: string) => void }) {
  const st = useVicent();
  const [confirm, setConfirm] = useState<"keep" | "delete" | null>(null);
  const [busy, setBusy] = useState(false);
  // A fresh look for a new release when the page opens (nothing downloaded).
  useEffect(() => void refreshVicent(true), []);
  if (!st || st === "off") return null;
  const s = st;
  const run = (p: Promise<unknown>) => {
    setBusy(true);
    p.catch((e: Error) => onError(e.message)).finally(() => setBusy(false));
  };
  const installing = s.state === "installing" && s.install;
  return (
    <section className="card" aria-label="Vicent">
      <div className="flex items-start gap-3 p-4">
        <span className="ic">
          <Icon name="vicent" size={16} />
        </span>
        <div className="min-w-0 flex-1">
          <p className="h3 text-[13.5px]">
            Vicent{s.version ? <span className="sub ml-2 font-mono text-[11px]">{s.version}</span> : null}
          </p>
          <p className="sub">
            {!s.installed
              ? "Not installed."
              : s.external
                ? "Set by BRINE_VICENT_BIN on this computer: Brine does not update or remove the app itself."
                : `App ${formatBytes(s.app_bytes)} · projects ${formatBytes(s.data_bytes)}`}
          </p>
        </div>
        {!s.installed ? (
          <button type="button" className="link text-[12px]" onClick={() => navigate("/vicent")}>
            Open
          </button>
        ) : null}
      </div>
      {installing ? (
        <div className="px-4 pb-4">
          <Progress job={s.install!} onCancel={() => run(vicent.cancel())} />
        </div>
      ) : null}
      {s.installed && s.update && !installing ? (
        <div className="flex flex-wrap items-center gap-3 border-t border-[var(--line)] px-4 py-3">
          <p className="flex-1 text-[13px] text-[var(--t1)]">
            Vicent {s.release_version} is available
            {s.release_size ? <span className="sub"> · {formatBytes(s.release_size)}</span> : null}
          </p>
          {s.can_manage ? (
            <button type="button" className="btn primary sm" disabled={busy} onClick={() => run(vicent.install())}>
              Update
            </button>
          ) : null}
        </div>
      ) : null}
      <div className="flex flex-wrap items-center gap-3 border-t border-[var(--line)] px-4 py-3">
        <p className="flex-1 text-[13px] text-[var(--t1)]">Show Vicent in the menu</p>
        <Switch
          on={!s.hidden}
          label="Show Vicent in the menu"
          disabled={busy || !s.can_manage}
          onChange={(v) => run(vicent.setHidden(!v))}
        />
      </div>
      {s.installed && !s.external && s.can_manage ? (
        <div className="flex flex-wrap items-center gap-2 border-t border-[var(--line)] p-4">
          <button type="button" className="btn sm" disabled={busy || !!installing} onClick={() => setConfirm("keep")}>
            Remove the app
          </button>
          <button
            type="button"
            className="btn sm danger"
            disabled={busy || !!installing}
            onClick={() => setConfirm("delete")}
          >
            Remove the app and its projects
          </button>
        </div>
      ) : null}
      {s.installed && s.external && s.data_bytes > 0 && s.can_manage ? (
        <div className="border-t border-[var(--line)] p-4">
          <button type="button" className="btn sm danger" disabled={busy} onClick={() => setConfirm("delete")}>
            Delete Vicent's projects
          </button>
        </div>
      ) : null}
      {confirm === "keep" ? (
        <ConfirmSheet
          title="Remove Vicent?"
          body="Vicent stops and its app is removed. Your projects stay on this computer, and come back if you install it again."
          action="Remove the app"
          onConfirm={() => run(vicent.remove("keep"))}
          onClose={() => setConfirm(null)}
        />
      ) : confirm === "delete" ? (
        <ConfirmSheet
          title="Remove Vicent and its projects?"
          body={`Vicent stops, and its projects (${formatBytes(s.data_bytes)}) are deleted from this computer for good. This cannot be undone.`}
          action="Delete for good"
          danger
          onConfirm={() => run(vicent.remove("delete"))}
          onClose={() => setConfirm(null)}
        />
      ) : null}
    </section>
  );
}
