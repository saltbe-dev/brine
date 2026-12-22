// The Chip tab, under Vicent in the menu: Chip's own screens in a frame,
// served by Chip's server (lib/chip.ts, docs/chip.md), or, while the person
// does not use Chip, Brine's showcase of it. Brine carries none of Chip's
// screens; nothing here opens a window.
import { useCallback, useEffect, useRef, useState, type CSSProperties } from "react";
import { cn } from "../brand";
import { api, ApiError, type ChipStatus } from "../lib/api";
import {
  CHIP_SANDBOX,
  chipFrame,
  chipView,
  readChipMessage,
  refreshChip,
  setChipStatus,
  ticketMessage,
  useChip,
  useChipEmbed,
  type ChipEmbedError,
} from "../lib/chip";
import { frameSlot, useRect, type Rect } from "../lib/frame-slot";
import { useReadOnly } from "../lib/me";
import { navigate, type Route } from "../lib/router";
import { Icon, type IconName } from "./icons";
import { Calling, Mascot } from "./mascot";
import { AppShell, PageTitle } from "./shell";

const slot = frameSlot();

// ---------- the menu

/** "Chip" in the menu, right under Vicent: its mascot, idling. */
export function ChipNav({ current, go }: { current: boolean; go: (path: string) => void }) {
  const st = useChip();
  if (!st || st === "off") return null;
  return (
    <button
      type="button"
      className="nav chip-nav"
      aria-current={current ? "page" : undefined}
      onClick={() => go("/chip")}
    >
      <Mascot size={11} busy className="nav-mascot" />
      <span className="trunc">Chip</span>
    </button>
  );
}

// ---------- the frame, kept for the visit

/** Chip's frame, at the App's level: switching tabs hides it, coming back finds it as it was. */
export function ChipHost({ route }: { route: Route }) {
  const st = useChip();
  const readOnly = useReadOnly();
  const e = useChipEmbed();
  const active = route.name === "chip";
  const usable = !readOnly && chipView(st).kind === "frame";
  const el = slot.use();
  const rect = useRect(active ? el : null);
  const lastRect = useRef<Rect | null>(null);
  if (rect) lastRect.current = rect;
  const frame = useRef<HTMLIFrameElement>(null);

  // Opening the tab opens the frame, once; it stays while Chip is used.
  useEffect(() => {
    if (active && usable) chipFrame.open();
  }, [active, usable]);
  useEffect(() => {
    if (!usable) chipFrame.drop();
  }, [usable]);

  // The frame's messages: from its window and Chip's origin only. A new
  // ticket goes back to Chip's origin only.
  const asking = useRef(false);
  const accountPage = useRef<string | undefined>(undefined);
  accountPage.current = st && st !== "off" ? st.account_page : undefined;
  useEffect(() => {
    const on = (ev: MessageEvent) => {
      const win = frame.current?.contentWindow ?? null;
      const m = readChipMessage(ev, e.origin, win);
      if (m === "ready") chipFrame.loaded();
      // Chip's page never moves Brine's: Brine opens Saltbe's account page,
      // the address it knows, in a new tab.
      if (m === "open-account") {
        if (accountPage.current) window.open(accountPage.current, "_blank", "noopener,noreferrer");
        return;
      }
      if (m !== "need-ticket" || asking.current || !e.origin) return;
      asking.current = true;
      const origin = e.origin;
      api
        .chipEmbed()
        .then((r) => {
          if (r.origin === origin) win?.postMessage(ticketMessage(r.ticket), origin);
        })
        .catch((err: unknown) => {
          // Chip's page says it waits for Brine; the menu and the tab follow
          // the new status (signed out, no Chip).
          if (err instanceof ApiError) void refreshChip();
        })
        .finally(() => {
          asking.current = false;
        });
    };
    window.addEventListener("message", on);
    return () => window.removeEventListener("message", on);
  }, [e.origin]);

  if (!e.src) return null;
  const show = active && usable && !!rect && !e.error;
  const r = rect ?? lastRect.current;
  const style: CSSProperties = {
    position: "fixed",
    top: r?.top ?? 0,
    left: r?.left ?? 0,
    width: r?.width ?? 0,
    height: r?.height ?? 0,
    visibility: show ? "visible" : "hidden",
    opacity: show && e.loaded ? 1 : 0,
    pointerEvents: show ? "auto" : "none",
    zIndex: 5,
  };
  return (
    <iframe
      ref={frame}
      src={e.src}
      title="Chip"
      sandbox={CHIP_SANDBOX}
      referrerPolicy="no-referrer"
      allow="clipboard-write"
      aria-hidden={!show}
      tabIndex={show ? 0 : -1}
      className="chip-frame border-0 lg:rounded-[14px]"
      style={style}
    />
  );
}

// ---------- the page

export function ChipPage({ route, onError }: { route: Route; onError: (m: string) => void }) {
  const st = useChip();
  const v = chipView(st);
  const title = <PageTitle>Chip</PageTitle>;
  let body;
  if (v.kind === "loading") body = <div className="m-3 card h-60 animate-pulse opacity-60 lg:m-0" />;
  else if (v.kind === "unavailable")
    body = (
      <Notice
        who
        title="Chip is not offered by this Brine"
        text="It was started with BRINE_CHIP_URL=off. Your agents use Brine's own memory."
      />
    );
  else if (v.kind === "frame") body = <Frame st={st as ChipStatus} />;
  else body = <Showcase st={st as ChipStatus} action={v.action} onError={onError} />;
  return (
    <AppShell route={route} title={title} onError={onError} bare={v.kind === "frame"}>
      {body}
    </AppShell>
  );
}

/** Where the frame goes, and what shows while it loads or cannot. */
function Frame({ st }: { st: ChipStatus }) {
  const e = useChipEmbed();
  const readOnly = useReadOnly();
  const ref = useCallback((el: HTMLDivElement | null) => slot.set(el), []);
  const err: ChipEmbedError | null = readOnly ? { state: "view-only", message: "" } : e.error;
  return (
    <div className="relative flex min-h-0 flex-1 flex-col">
      <ExportBar st={st} />
      <VaultBar st={st} />
      <div ref={ref} className="chip-slot min-h-0 flex-1 lg:rounded-[14px]" />
      {err ? <FrameError err={err} /> : !e.loaded ? <Opening /> : null}
    </div>
  );
}

/** While Chip opens: its mascot and a line, then the frame fades in over it. */
function Opening() {
  return (
    <div className="chip-opening" role="status">
      <Calling />
    </div>
  );
}

const ERRORS: Record<string, { title: string; text: string; icon: IconName }> = {
  "sign-in": {
    title: "Sign in to Saltbe again",
    text: "Chip did not take Brine's Saltbe sign-in. Sign in again in Settings, then come back.",
    icon: "user",
  },
  "no-chip": {
    title: "This account has no Chip now",
    text: "Your Saltbe account does not have Chip anymore. Your agents use Brine's own memory until it does.",
    icon: "user",
  },
  off: { title: "Chip is off", text: "Turn it on again to see your notes here.", icon: "memory" },
  unreachable: {
    title: "Chip cannot be reached right now",
    text: "Brine could not open Chip's screens. Check this computer's connection, then try again.",
    icon: "cloud",
  },
  "view-only": {
    title: "Not on a view-only device",
    text: "Chip's screens can change your notes, so they open only on this computer or a device with full access.",
    icon: "eye",
  },
};

function FrameError({ err }: { err: ChipEmbedError }) {
  const m = ERRORS[err.state] ?? ERRORS.unreachable!;
  return (
    <Notice who title={m.title} text={m.text}>
      <div className="flex flex-wrap justify-center gap-2">
        {err.state === "sign-in" ? (
          <button type="button" className="btn primary" onClick={() => navigate("/settings/account")}>
            <Icon name="user" size={14} /> Open Settings
          </button>
        ) : null}
        {err.state !== "view-only" ? (
          <button
            type="button"
            className={cn("btn", err.state !== "sign-in" && "primary")}
            onClick={() => chipFrame.retry()}
          >
            <Icon name="refresh" size={14} /> Try again
          </button>
        ) : null}
      </div>
    </Notice>
  );
}

/** Over the frame while the account may only export its notes: until when, and the way back. */
function ExportBar({ st }: { st: ChipStatus }) {
  if (!st.export) return null;
  const day = new Date(st.export.until).toLocaleDateString(undefined, {
    day: "numeric",
    month: "long",
    year: "numeric",
  });
  return (
    <p className="chip-vault-bar chip-export-bar" role="status">
      <Icon name="warn" size={13} />
      <span className="min-w-0 flex-1">
        {`Your Chip subscription ended. Until ${day} you can export your notes here. Your agents use Brine's own memory.`}
      </span>
      {st.account_page ? (
        <a className="link shrink-0" href={st.account_page} target="_blank" rel="noopener noreferrer">
          Subscribe again
        </a>
      ) : null}
    </p>
  );
}

/** A thin line over the frame while Brine, which keeps the notes, is not connected to Chip. */
function VaultBar({ st }: { st: ChipStatus }) {
  const v = st.vault;
  if (!v || v.state === "connected" || v.state === "cloud" || v.state === "ended") return null;
  const text: Record<string, string> = {
    connecting: "Brine keeps your notes on this computer and is connecting to Chip…",
    replaced:
      "Another computer took over this account's notes. Stop using Chip and use it again in Settings to keep them here.",
    "old-server": "Chip's server is older than this Brine: your notes come back after its update.",
  };
  return (
    <p className="chip-vault-bar" role="status">
      {v.state === "connecting" ? <span className="live-dot" aria-hidden /> : <Icon name="shield" size={13} />}
      <span>{text[v.state]}</span>
    </p>
  );
}

function Notice({
  title,
  text,
  who,
  children,
}: {
  title: string;
  text: string;
  who?: boolean;
  children?: React.ReactNode;
}) {
  return (
    <div role="status" className="chip-notice">
      {who ? <Mascot size={26} /> : null}
      <p className="h3 text-[15px]">{title}</p>
      <p className="max-w-md text-[13px] text-[var(--t2)]">{text}</p>
      {children}
    </div>
  );
}

// ---------- the showcase, while Chip is not used

function Showcase({
  st,
  action,
  onError,
}: {
  st: ChipStatus;
  action: "sign-in" | "grant" | "use" | "get";
  onError: (m: string) => void;
}) {
  const readOnly = useReadOnly();
  const [busy, setBusy] = useState(false);
  const use = () => {
    setBusy(true);
    api
      .setChip(true)
      .then((r) => {
        setChipStatus(r.status);
        // The sign-in lacks the chip scope: Settings signs in again.
        if (r.sign_in) navigate("/settings/account");
      })
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  let cta;
  if (action === "sign-in")
    cta = (
      <button
        type="button"
        className="btn primary lg"
        disabled={readOnly}
        onClick={() => navigate("/settings/account")}
      >
        <Icon name="user" size={15} /> Sign in with Saltbe
      </button>
    );
  else if (action === "grant")
    cta = (
      <button
        type="button"
        className="btn primary lg"
        disabled={readOnly}
        onClick={() => navigate("/settings/account")}
      >
        <Icon name="user" size={15} /> Sign in again to use Chip
      </button>
    );
  else if (action === "get")
    cta = st.account_page ? (
      <a className="btn primary lg" href={st.account_page} target="_blank" rel="noopener noreferrer">
        Get Chip <Icon name="ext" size={14} />
      </a>
    ) : null;
  else
    cta = (
      <button type="button" className="btn primary lg" disabled={busy || readOnly} onClick={use}>
        Use Chip
      </button>
    );
  return (
    <div className="scroll px-3 pb-24 lg:px-6 lg:pb-8">
      <div className="chip-intro mx-auto flex max-w-[640px] flex-col gap-5 pt-6 sm:gap-6 lg:pt-12">
        <header className="flex flex-col items-center gap-3 text-center">
          <Mascot size={44} busy className="chip-hero" />
          <div>
            <h2 className="h1 text-[24px] lg:text-[28px]">Chip</h2>
            <p className="sub mt-1 text-[14px]">Memory for your agents, from one session to the next</p>
          </div>
        </header>

        <Scene />

        <ul className="grid gap-2 sm:grid-cols-3 sm:gap-2.5" aria-label="What Chip does">
          <Benefit
            icon="memory"
            title="Remembers"
            text="Decisions, fixes and facts one session learned, found by the next, whatever the CLI."
          />
          <Benefit
            icon="spark"
            title="Fewer tokens"
            text="Agents search the notes and start with a short brief, instead of reading it all again."
          />
          <Benefit
            icon="shield"
            title="Yours"
            text="With Chip, the notes stay on this computer, sealed. Chip Cloud keeps them online."
          />
        </ul>

        <div className="flex flex-col items-center gap-2">
          {cta}
          {readOnly ? (
            <p className="sub text-[12px]">Only this computer or a device with full access can turn Chip on.</p>
          ) : action === "get" ? (
            <p className="sub text-[12px]">Chip comes with your Saltbe account. Once it has Chip, come back here.</p>
          ) : null}
        </div>
      </div>
    </div>
  );
}

/**
 * The idea in one picture: an agent hits an error, calls Chip, and finds the
 * fix an earlier session wrote. Drawn, not a screenshot; it plays once, and
 * not at all with reduced motion.
 */
function Scene() {
  return (
    <div className="chip-show" aria-hidden>
      <p className="cs-line">
        <span className="cs-cli">codex</span> go build: <span className="cs-err">undefined: slices.Chunk</span>
      </p>
      <Calling className="cs-calling" />
      <div className="cs-note">
        <span className="cs-kind">fix</span>
        <span className="cs-text">slices.Chunk needs Go 1.23: bump the go line in go.mod</span>
        <span className="cs-from">claude · 3 days ago</span>
      </div>
    </div>
  );
}

function Benefit({ icon, title, text }: { icon: IconName; title: string; text: string }) {
  return (
    <li className="card flex gap-3 p-3 sm:flex-col sm:gap-1.5 sm:p-3.5">
      <Icon name={icon} size={18} className="mt-0.5 shrink-0 text-[var(--chip-ink)] sm:mt-0" />
      <div className="min-w-0">
        <p className="h3 text-[13.5px]">{title}</p>
        <p className="sub mt-0.5 text-[12.5px] sm:mt-1.5">{text}</p>
      </div>
    </li>
  );
}
