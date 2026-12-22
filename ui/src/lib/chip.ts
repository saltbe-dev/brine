// The Chip tab: Chip's own screens, served by Chip's server, in a frame
// inside Brine (docs/chip.md). Brine carries none of them. Its daemon asks
// Chip for a ticket with the Saltbe sign-in (POST /api/v1/chip/embed); the
// page never sees the Saltbe token, only a ticket that works once, for a
// minute, which the frame trades for a token of its own.
//
//   frame → Brine  {type: "chip:ready"}          loaded
//   frame → Brine  {type: "chip:need-ticket"}    no ticket yet, a 401, or its token ends soon
//   Brine → frame  {type: "chip:ticket", ticket} posted to Chip's origin only
//   frame → Brine  {type: "chip:open-account"}  the person asked to get Chip again
//                                               (export mode): Brine opens Saltbe's account page
import { useSyncExternalStore } from "react";
import { api, ApiError, type ChipStatus } from "./api";
import { feed } from "./feed";

/**
 * The frame's sandbox: what Chip's page needs, and nothing that opens a
 * window or moves Brine's page (no popups, no top navigation).
 * allow-same-origin lets Chip's page call its own server; it is safe because
 * the frame is another origin than Brine's page.
 */
export const CHIP_SANDBOX = ["allow-scripts", "allow-same-origin", "allow-forms", "allow-downloads"].join(" ");

// ---------- Chip's status, shared by the menu and the tab

/** null: not asked yet; "off": this Brine does not offer Chip. */
export type ChipValue = ChipStatus | null | "off";

let value: ChipValue = null;
const listeners = new Set<() => void>();
let started = false;
let wasConnected = false;

function set(v: ChipValue): void {
  value = v;
  for (const l of listeners) l();
}

export function refreshChip(): Promise<void> {
  return api
    .chip()
    .then((s) => set(s.available ? s : "off"))
    .catch(() => {});
}

function start(): void {
  if (started) return;
  started = true;
  feed.on("chip.changed", () => void refreshChip());
  feed.on("saltbe.changed", () => void refreshChip());
  feed.subscribe(() => {
    const c = feed.getSnapshot().connected;
    if (c && !wasConnected) void refreshChip();
    wasConnected = c;
  });
  void refreshChip();
}

/** Chip's status, or null until known, or "off" for a Brine that does not offer it. */
export function useChip(): ChipValue {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      start();
      return () => listeners.delete(l);
    },
    () => value,
    () => value,
  );
}

/** Applies a status Brine sent back (turning Chip on or off). */
export function setChipStatus(s: ChipStatus): void {
  set(s.available ? s : "off");
}

/** What the tab shows: Chip's screens, or Brine's showcase of it. */
export type ChipView =
  | { kind: "loading" }
  | { kind: "unavailable" }
  | { kind: "frame" }
  | { kind: "showcase"; action: "sign-in" | "grant" | "use" | "get" };

export function chipView(st: ChipValue): ChipView {
  if (st === null) return { kind: "loading" };
  if (st === "off") return { kind: "unavailable" };
  // Chip's screens also while the account may only export its notes.
  if (st.active || st.export) return { kind: "frame" };
  if (!st.signed_in) return { kind: "showcase", action: "sign-in" };
  // Without the chip scope Saltbe does not say whether the account has Chip.
  if (!st.scope) return { kind: "showcase", action: st.enabled ? "grant" : "use" };
  if (!st.has_chip) return { kind: "showcase", action: "get" };
  return { kind: "showcase", action: "use" };
}

// ---------- the frame's messages

export type ChipMessage = "ready" | "need-ticket" | "open-account";

/** A message from Chip's frame: from its window and Chip's origin only. */
export function readChipMessage(
  e: { origin: string; source: unknown; data: unknown },
  frameOrigin: string | null,
  frameWindow: unknown,
): ChipMessage | null {
  if (!frameOrigin || e.origin !== frameOrigin || !frameWindow || e.source !== frameWindow) return null;
  const d = e.data as { type?: unknown } | null;
  if (typeof d !== "object" || d === null) return null;
  if (d.type === "chip:ready") return "ready";
  if (d.type === "chip:need-ticket") return "need-ticket";
  if (d.type === "chip:open-account") return "open-account";
  return null;
}

/** The answer to need-ticket. */
export function ticketMessage(ticket: string): { type: "chip:ticket"; ticket: string } {
  return { type: "chip:ticket", ticket };
}

// ---------- the frame, kept for the visit

/** Why Brine has no frame: off, sign-in, no-chip, unreachable, view-only. */
export interface ChipEmbedError {
  state: string;
  message: string;
}

export interface EmbedState {
  /** The frame's first address (Chip's /embed#ticket=…): its ticket is used up at once. */
  src: string | null;
  origin: string | null;
  loaded: boolean;
  error: ChipEmbedError | null;
  busy: boolean;
}

const EMPTY: EmbedState = { src: null, origin: null, loaded: false, error: null, busy: false };
let embed: EmbedState = EMPTY;
const embedListeners = new Set<() => void>();

function setEmbed(p: Partial<EmbedState>): void {
  embed = { ...embed, ...p };
  for (const l of embedListeners) l();
}

export function useChipEmbed(): EmbedState {
  return useSyncExternalStore(
    (l) => {
      embedListeners.add(l);
      return () => embedListeners.delete(l);
    },
    () => embed,
    () => embed,
  );
}

export function embedError(e: unknown): ChipEmbedError {
  if (e instanceof ApiError) {
    if (e.status === 403) return { state: "view-only", message: e.message };
    const b = e.body as { state?: unknown } | undefined;
    return { state: typeof b?.state === "string" ? b.state : "unreachable", message: e.message };
  }
  return { state: "unreachable", message: e instanceof Error ? e.message : String(e) };
}

export const chipFrame = {
  /** Opens the frame (once per visit, or again after a retry or a drop). */
  open(): void {
    if (embed.busy || embed.src || embed.error) return;
    setEmbed({ busy: true, error: null });
    api
      .chipEmbed()
      .then((r) => setEmbed({ src: r.url, origin: r.origin, loaded: false, busy: false }))
      .catch((e: unknown) => setEmbed({ error: embedError(e), busy: false }));
  },
  loaded(): void {
    if (!embed.loaded) setEmbed({ loaded: true });
  },
  /** The frame goes (Chip turned off, the account changed). */
  drop(): void {
    if (embed !== EMPTY && !embed.busy) setEmbed(EMPTY);
  },
  /** Try again after an error: a new frame. */
  retry(): void {
    setEmbed(EMPTY);
    chipFrame.open();
  },
};

/** Tests: back to the start. */
export function resetChip(): void {
  value = null;
  started = false;
  wasConnected = false;
  embed = EMPTY;
}
