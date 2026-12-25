import { useEffect, useState } from "react";
import { cn } from "../brand";
import { Icon } from "./icons";

/** Chip's memory tools, under whatever prefix the CLI gives them. */
const MEMORY_TOOLS = new Set(["memory_search", "memory_related", "memory_write", "memory_timeline", "memory_forget"]);

/** Whether a tool call goes to Chip: one of the memory tools, while Chip is on. */
export function callsChip(tool: string | undefined, chipOn: boolean): boolean {
  const bare = (tool ?? "").split("__").pop() ?? "";
  return chipOn && MEMORY_TOOLS.has(bare);
}

function reducedMotion(): MediaQueryList | undefined {
  return typeof matchMedia === "undefined" ? undefined : matchMedia("(prefers-reduced-motion: reduce)");
}

/** Whether this device asked for less motion; follows the setting live. */
function useReducedMotion(): boolean {
  const [still, setStill] = useState(() => reducedMotion()?.matches ?? false);
  useEffect(() => {
    const m = reducedMotion();
    if (!m) return;
    const on = () => setStill(m.matches);
    m.addEventListener?.("change", on);
    return () => m.removeEventListener?.("change", on);
  }, []);
  return still;
}

/**
 * Chip: a green chip with pins on every side and two eyes. Moving (the "m-live"
 * class on an ancestor) it tilts from side to side, looks around, its core
 * glows and sparks blink near it, as in Saltbe's animation.
 */
export function ChipFace() {
  const pins = [8.6, 12, 15.4];
  return (
    <svg viewBox="0 0 24 24" width="100%" height="100%" overflow="visible" aria-hidden>
      <defs>
        <linearGradient id="mascot-chip" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#8af0b1" />
          <stop offset="1" stopColor="#3fcf78" />
        </linearGradient>
        <linearGradient id="mascot-chip-core" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#5ee08f" />
          <stop offset="1" stopColor="#38c06c" />
        </linearGradient>
      </defs>
      <g className="cf-sparks" fill="#eafff2">
        <circle className="cf-spark" cx="1.2" cy="5" r="0.55" />
        <circle className="cf-spark" cx="22.6" cy="7.5" r="0.45" />
        <circle className="cf-spark" cx="4" cy="22.4" r="0.5" />
      </g>
      <g className="cf-tilt">
        <g fill="#c4f5d6" fillOpacity="0.9">
          {pins.map((p) => (
            <g key={p}>
              <rect x={p - 0.8} y="2.4" width="1.6" height="4.2" rx="0.8" />
              <rect x={p - 0.8} y="17.4" width="1.6" height="4.2" rx="0.8" />
              <rect x="2.4" y={p - 0.8} width="4.2" height="1.6" rx="0.8" />
              <rect x="17.4" y={p - 0.8} width="4.2" height="1.6" rx="0.8" />
            </g>
          ))}
        </g>
        <rect x="5.6" y="5.6" width="12.8" height="12.8" rx="3.2" fill="url(#mascot-chip)" />
        <rect x="7.4" y="7.4" width="9.2" height="9.2" rx="2.2" fill="url(#mascot-chip-core)" />
        <rect className="cf-core" x="7.4" y="7.4" width="9.2" height="9.2" rx="2.2" fill="#d9ffe8" fillOpacity="0" />
        <path
          className="cf-eyes"
          d="M11.2 10.3v3.2M13.2 10.3v3.2"
          stroke="#f4fff8"
          strokeWidth="1.15"
          strokeLinecap="round"
        />
      </g>
    </svg>
  );
}

/**
 * Gunter: a blue penguin with a frown, holding a shield. Moving ("m-live" on
 * an ancestor) it plays Saltbe's loop: the shield sends a ripple, goes away
 * while the penguin spreads both wings, sways and blinks, comes back with a
 * flash, and stops a red spark with another ripple.
 */
export function GunterFace() {
  return (
    <svg viewBox="0 0 24 24" width="100%" height="100%" overflow="visible" aria-hidden>
      <defs>
        <linearGradient id="mascot-gunter" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#8fdcfc" />
          <stop offset="1" stopColor="#38bdf8" />
        </linearGradient>
      </defs>
      <g className="gf-bird">
        <g className="gf-wing-l">
          <ellipse cx="4.6" cy="13.6" rx="3" ry="1.5" transform="rotate(-18 4.6 13.6)" fill="#56c7f7" />
        </g>
        <g className="gf-wing-r">
          <ellipse cx="17.4" cy="13.6" rx="3" ry="1.5" transform="rotate(18 17.4 13.6)" fill="#56c7f7" />
        </g>
        <path
          d="M6.6 20.6C5.6 20.6 5 19.2 5 16.6v-6C5 6.6 7.6 4 11 4s6 2.6 6 6.6v6c0 2.6-.7 4-2 4z"
          fill="url(#mascot-gunter)"
        />
        <path
          d="M7.4 15.2c1.6-.9 5.4-.9 7 0v2.9c0 1.5-1.5 2-3.5 2s-3.5-.5-3.5-2z"
          fill="#ffffff"
          fillOpacity="0.22"
          stroke="#ffffff"
          strokeOpacity="0.45"
          strokeWidth="0.5"
        />
        <path
          className="gf-eyes"
          d="M7.8 9.1l2.3.6M14.3 9.1l-2.3.6M9 9.5v1.5M13.1 9.5v1.5"
          stroke="#ffffff"
          strokeWidth="0.95"
          strokeLinecap="round"
        />
        <path d="M10.2 11.5h1.7l-.85 1.1z" fill="#f5b82e" />
      </g>
      <circle
        className="gf-ring"
        cx="17.2"
        cy="15"
        r="5.2"
        fill="none"
        stroke="#7dd3fc"
        strokeWidth="0.6"
        opacity="0"
      />
      <circle className="gf-spark" cx="23.4" cy="14.6" r="0.75" fill="#ff6b4a" opacity="0" />
      <g className="gf-shield">
        <path
          className="gf-shield-face"
          d="M17.2 9.6l4.4 1.5v3.4c0 2.9-1.9 4.8-4.4 6-2.5-1.2-4.4-3.1-4.4-6v-3.4z"
          fill="#d6f1ff"
          fillOpacity="0.55"
          stroke="#f0faff"
          strokeWidth="0.9"
          strokeLinejoin="round"
        />
        <path
          d="M15.6 14.6l1.6 1.4 1.6-1.4"
          fill="none"
          stroke="#ffffff"
          strokeWidth="0.95"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </g>
    </svg>
  );
}

/** Chip's mascot (a green chip) in its dark circle with a soft glow; busy makes it move. */
export function Mascot({
  size = 22,
  busy = false,
  className,
  who = "chip",
}: {
  size?: number;
  busy?: boolean;
  className?: string;
  /** Whose mascot: Chip's chip (default) or Gunter's penguin. */
  who?: "chip" | "gunter";
}) {
  const still = useReducedMotion();
  return (
    <span
      className={cn("mascot", `mascot-${who}`, busy && !still && "busy m-live", still && "still", className)}
      style={{ ["--mascot-size" as string]: `${size}px` }}
      aria-hidden
    >
      <span className="mascot-body">{who === "gunter" ? <GunterFace /> : <ChipFace />}</span>
    </span>
  );
}

/**
 * "Calling Chip…" while one of Chip's memory tools runs: its mascot, the
 * words, three dots in its color and a chevron. With onToggle the chevron
 * opens the call's details.
 */
export function Calling({
  title,
  done,
  open,
  onToggle,
  className,
}: {
  /** What the call does, in words (shown on hover). */
  title?: string;
  /** The call is over: Chip's mascot rests and says what Chip did. */
  done?: string;
  open?: boolean;
  onToggle?: () => void;
  className?: string;
}) {
  const still = useReducedMotion();
  const body = (
    <>
      <Mascot busy={!done} size={20} />
      <span className="calling-text">{done ?? "Calling Chip"}</span>
      {done ? null : (
        <span className="calling-dots" aria-hidden>
          <i />
          <i />
          <i />
        </span>
      )}
      <Icon name="chev-r" size={14} className={cn("calling-chev", open && "open")} />
    </>
  );
  const cls = cn("calling", "calling-chip", still && "still", done && "done", className);
  return onToggle ? (
    <button type="button" className={cls} title={title} aria-expanded={!!open} onClick={onToggle}>
      {body}
    </button>
  ) : (
    <div className={cls} role="status" title={title}>
      {body}
    </div>
  );
}

/** What Chip did, once a memory call is over. */
const CHIP_DONE: Record<string, string> = {
  memory_search: "Chip searched the notes",
  memory_related: "Chip followed a note",
  memory_write: "Chip kept a note",
  memory_timeline: "Chip read the project's history",
  memory_forget: "Chip forgot a note",
};

/** Words for a finished call to Chip. */
export function chipDone(tool: string | undefined, failed: boolean): string {
  if (failed) return "Chip could not answer";
  const bare = (tool ?? "").split("__").pop() ?? "";
  return CHIP_DONE[bare] ?? "Chip answered";
}

/**
 * Whether a call to Chip still shows as calling: while it runs, and for at
 * least minMs after it appeared live, so a quick call is seen at all.
 */
export function useCallingLinger(running: boolean, appearedLive: boolean, minMs = 1500): boolean {
  const [linger, setLinger] = useState(appearedLive);
  useEffect(() => {
    if (!linger) return;
    const t = setTimeout(() => setLinger(false), minMs);
    return () => clearTimeout(t);
  }, [linger, minMs]);
  return running || linger;
}
