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

/** Chip's mascot (a purple pill) in its dark circle with a soft glow; busy makes it move. */
export function Mascot({ size = 22, busy = false, className }: { size?: number; busy?: boolean; className?: string }) {
  const still = useReducedMotion();
  return (
    <span
      className={cn("mascot", "mascot-chip", busy && !still && "busy", still && "still", className)}
      style={{ ["--mascot-size" as string]: `${size}px` }}
      aria-hidden
    >
      <span className="mascot-body">
        <ChipFace />
      </span>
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
  open,
  onToggle,
  className,
}: {
  /** What the call does, in words (shown on hover). */
  title?: string;
  open?: boolean;
  onToggle?: () => void;
  className?: string;
}) {
  const still = useReducedMotion();
  const body = (
    <>
      <Mascot busy size={20} />
      <span className="calling-text">Calling Chip</span>
      <span className="calling-dots" aria-hidden>
        <i />
        <i />
        <i />
      </span>
      <Icon name="chev-r" size={14} className={cn("calling-chev", open && "open")} />
    </>
  );
  const cls = cn("calling", "calling-chip", still && "still", className);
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
