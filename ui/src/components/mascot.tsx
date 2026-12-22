import { useEffect, useState } from "react";
import { cn } from "../brand";
import { Icon } from "./icons";

/** Saltbe's mascots: Brine (a teal cube) and Chip (a purple pill). */
export type MascotWho = "brine" | "chip";

/** Chip's memory tools, under whatever prefix the CLI gives them. */
const MEMORY_TOOLS = new Set(["memory_search", "memory_related", "memory_write", "memory_timeline", "memory_forget"]);

/** Who a tool call goes to: Chip for the memory tools while Chip is on, Brine otherwise. */
export function callee(tool: string | undefined, chipOn: boolean): MascotWho {
  const bare = (tool ?? "").split("__").pop() ?? "";
  return chipOn && MEMORY_TOOLS.has(bare) ? "chip" : "brine";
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

function BrineFace() {
  return (
    <svg viewBox="0 0 24 24" width="100%" height="100%" aria-hidden>
      <defs>
        <linearGradient id="mascot-brine" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#5eead4" />
          <stop offset="1" stopColor="#14b8a6" />
        </linearGradient>
      </defs>
      <rect x="3.5" y="3.5" width="17" height="17" rx="4.5" fill="url(#mascot-brine)" />
      <rect x="3.5" y="3.5" width="17" height="17" rx="4.5" fill="none" stroke="#ccfbf1" strokeOpacity="0.55" />
      <circle cx="10" cy="10.6" r="0.9" fill="#f0fdfa" />
      <circle cx="14" cy="10.6" r="0.9" fill="#f0fdfa" />
      <path d="M10.3 13.2c.5 1.3 2.9 1.3 3.4 0" fill="none" stroke="#f0fdfa" strokeWidth="1.1" strokeLinecap="round" />
    </svg>
  );
}

function ChipFace() {
  return (
    <svg viewBox="0 0 24 24" width="100%" height="100%" aria-hidden>
      <defs>
        <linearGradient id="mascot-chip" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#a594fa" />
          <stop offset="1" stopColor="#7c5cf6" />
        </linearGradient>
      </defs>
      <rect x="2.5" y="6" width="19" height="13" rx="6.5" fill="url(#mascot-chip)" />
      <rect x="2.5" y="6" width="19" height="13" rx="6.5" fill="none" stroke="#ede9fe" strokeOpacity="0.5" />
      <path d="M10.3 9.9l-.3 2.4M14 9.9l-.3 2.4" stroke="#f5f3ff" strokeWidth="1.4" strokeLinecap="round" />
    </svg>
  );
}

/** A mascot in its dark circle with a soft glow; busy makes it move. */
export function Mascot({
  who,
  size = 22,
  busy = false,
  className,
}: {
  who: MascotWho;
  size?: number;
  busy?: boolean;
  className?: string;
}) {
  const still = useReducedMotion();
  return (
    <span
      className={cn("mascot", `mascot-${who}`, busy && !still && "busy", still && "still", className)}
      style={{ ["--mascot-size" as string]: `${size}px` }}
      data-who={who}
      aria-hidden
    >
      <span className="mascot-body">{who === "chip" ? <ChipFace /> : <BrineFace />}</span>
    </span>
  );
}

/**
 * "Calling Brine…" / "Calling Chip…" while a call runs: the mascot, the
 * words, three dots in the mascot's color and a chevron. With onToggle the
 * chevron opens the call's details.
 */
export function Calling({
  who,
  title,
  open,
  onToggle,
  className,
}: {
  who: MascotWho;
  /** What the call does, in words (shown on hover). */
  title?: string;
  open?: boolean;
  onToggle?: () => void;
  className?: string;
}) {
  const still = useReducedMotion();
  const body = (
    <>
      <Mascot who={who} busy size={20} />
      <span className="calling-text">{who === "chip" ? "Calling Chip" : "Calling Brine"}</span>
      <span className="calling-dots" aria-hidden>
        <i />
        <i />
        <i />
      </span>
      <Icon name="chev-r" size={14} className={cn("calling-chev", open && "open")} />
    </>
  );
  const cls = cn("calling", `calling-${who}`, still && "still", className);
  return onToggle ? (
    <button type="button" className={cls} title={title} aria-expanded={!!open} onClick={onToggle} data-who={who}>
      {body}
    </button>
  ) : (
    <div className={cls} role="status" title={title} data-who={who}>
      {body}
    </div>
  );
}
