import { useCallback, useEffect, useState } from "react";
import { api, type ChipStatus, type ChipVault } from "../lib/api";
import { useFeedEvent } from "../lib/feed";
import { Icon } from "./icons";
import { Mascot } from "./mascot";
import { navigate } from "../lib/router";

/** What the Chip card says, from the status. */
export type ChipState =
  | "off"
  | "sign-in"
  | "grant"
  | "no-chip"
  | "export"
  | "online"
  | "vault-offline"
  | "vault-connecting"
  | "replaced"
  | "old-server"
  | "unreachable"
  | "checking";

export function chipState(st: ChipStatus): ChipState {
  if (!st.enabled) return "off";
  if (!st.signed_in) return "sign-in";
  if (!st.scope) return "grant";
  if (!st.has_chip) return st.export ? "export" : "no-chip";
  if (st.vault?.state === "replaced") return "replaced";
  if (st.vault?.state === "old-server") return "old-server";
  const h = st.health;
  if (!h) return "checking";
  if (!h.reachable) return "unreachable";
  // Brine keeps the notes: offline means Brine is still connecting.
  if (h.vault === "offline") return st.vault ? "vault-connecting" : "vault-offline";
  return "online";
}

/** A size on disk, for people. */
function bytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(0)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

/** What the card says about Brine keeping the notes. */
function VaultLine({ v }: { v: ChipVault }) {
  const state: Record<ChipVault["state"], string> = {
    connected: "Connected to Chip.",
    connecting: "Connecting to Chip…",
    replaced: "Another computer took over this account's notes.",
    cloud: "This account keeps its notes in Chip's cloud.",
    "old-server": "Waiting for Chip's update.",
    ended: "Chip ended for this account: the notes stay here, sealed, until it has Chip again.",
  };
  return (
    <p className="sub mt-3 text-[12px]" aria-label="Notes on this computer">
      Notes kept on this computer, sealed: Brine cannot read them. {state[v.state]} {bytes(v.size)} on disk
      {v.last_sync ? <> · last sync {new Date(v.last_sync).toLocaleTimeString()}</> : null}
    </p>
  );
}

/** The Chip card: its status, the switch and a link to Chip. */
export function ChipView({
  st,
  busy,
  readOnly,
  onToggle,
  onSignIn,
}: {
  st: ChipStatus;
  busy: boolean;
  readOnly: boolean;
  onToggle: (on: boolean) => void;
  onSignIn: () => void;
}) {
  const state = chipState(st);
  const until = st.export
    ? new Date(st.export.until).toLocaleDateString(undefined, { day: "numeric", month: "long", year: "numeric" })
    : "";
  const line: Record<ChipState, string> = {
    export: `Your Chip subscription ended. Until ${until} you can export your notes, in the Chip tab. Sessions use Brine's own memory.`,
    off: "Your agents' memory, kept by Chip instead of Brine. Needs Chip on your Saltbe account.",
    "sign-in": "Sign in with Saltbe above to use Chip.",
    grant: "Sign in to Saltbe again to let Brine use Chip.",
    "no-chip": "This Saltbe account has no Chip. Brine keeps its own memory.",
    online: "On: sessions use Chip's memory.",
    "vault-offline":
      "Your chip-vault is offline: start it on the computer that keeps your notes. Until then sessions have no memory.",
    "vault-connecting": "On: Brine is connecting to Chip to keep your notes here. Until then sessions have no memory.",
    replaced:
      "Another computer took over this account's notes. Stop using Chip and use it again to keep them here instead.",
    "old-server":
      "Chip's server is older than this Brine: it will work after its update. Until then sessions have no memory.",
    unreachable: "Chip's server cannot be reached right now. Until then sessions have no memory.",
    checking: "On: checking Chip…",
  };
  const warn =
    state === "vault-offline" ||
    state === "vault-connecting" ||
    state === "replaced" ||
    state === "old-server" ||
    state === "unreachable" ||
    state === "no-chip" ||
    state === "export";
  return (
    <section className="card p-5" aria-label="Chip">
      <div className="flex flex-wrap items-center gap-3">
        <Mascot size={22} busy={state === "online"} />
        <div className="min-w-0 flex-1">
          <p className="h3">Chip</p>
          <p className={warn ? "sub c-wait" : "sub"} role="status">
            {line[state]}
          </p>
        </div>
        {st.enabled ? (
          <button type="button" className="btn sm" disabled={busy || readOnly} onClick={() => onToggle(false)}>
            Stop using Chip
          </button>
        ) : (
          <button type="button" className="btn primary sm" disabled={busy || readOnly} onClick={() => onToggle(true)}>
            Use Chip
          </button>
        )}
      </div>
      {state === "grant" ? (
        <button type="button" className="btn sm mt-3" disabled={busy || readOnly} onClick={onSignIn}>
          <Icon name="user" size={14} /> Sign in again
        </button>
      ) : null}
      {(state === "no-chip" || state === "export") && st.account_page ? (
        <a
          className="link mt-2 inline-block text-[12px]"
          href={st.account_page}
          target="_blank"
          rel="noopener noreferrer"
        >
          Your Saltbe account
        </a>
      ) : null}
      {st.active || st.export ? (
        // Chip opens inside Brine, in its tab: never in another window.
        <button type="button" className="btn sm mt-3" onClick={() => navigate("/chip")}>
          <Mascot size={9} /> Open Chip
        </button>
      ) : null}
      {st.enabled && st.vault ? <VaultLine v={st.vault} /> : null}
      {st.enabled ? (
        <p className="sub mt-3 text-[12px]">
          While Chip is on, Brine's own notes stay on this computer, untouched, and new sessions do not use them.
        </p>
      ) : null}
    </section>
  );
}

/** Loads the status and follows its changes. */
export function ChipPanel({
  readOnly,
  onSignIn,
  onError,
}: {
  readOnly: boolean;
  onSignIn: () => void;
  onError: (m: string) => void;
}) {
  const [st, setSt] = useState<ChipStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const load = useCallback(() => {
    api
      .chip()
      .then(setSt)
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(load, [load]);
  useFeedEvent("chip.changed", load);
  useFeedEvent("saltbe.changed", load);
  if (!st?.available) return null;
  const toggle = (on: boolean) => {
    setBusy(true);
    api
      .setChip(on)
      .then((r) => {
        setSt(r.status);
        if (r.sign_in && r.status.signed_in) onSignIn();
      })
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  return <ChipView st={st} busy={busy} readOnly={readOnly} onToggle={toggle} onSignIn={onSignIn} />;
}

/** Whether Brine uses Chip now (turned on, and the account has it). */
export function useChipActive(): boolean {
  const [active, setActive] = useState(false);
  const load = useCallback(() => {
    api
      .chip()
      .then((st) => setActive(st.active))
      .catch(() => setActive(false));
  }, []);
  useEffect(load, [load]);
  useFeedEvent("chip.changed", load);
  useFeedEvent("saltbe.changed", load);
  return active;
}
