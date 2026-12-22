import { useCallback, useEffect, useState } from "react";
import { api, type ChipStatus } from "../lib/api";
import { useFeedEvent } from "../lib/feed";
import { Icon } from "./icons";

/** What the Chip card says, from the status. */
export type ChipState =
  "off" | "sign-in" | "grant" | "no-chip" | "online" | "vault-offline" | "unreachable" | "checking";

export function chipState(st: ChipStatus): ChipState {
  if (!st.enabled) return "off";
  if (!st.signed_in) return "sign-in";
  if (!st.scope) return "grant";
  if (!st.has_chip) return "no-chip";
  const h = st.health;
  if (!h) return "checking";
  if (!h.reachable) return "unreachable";
  if (h.vault === "offline") return "vault-offline";
  return "online";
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
  const line: Record<ChipState, string> = {
    off: "Your agents' memory, kept by Chip instead of Brine. Needs Chip on your Saltbe account.",
    "sign-in": "Sign in with Saltbe above to use Chip.",
    grant: "Sign in to Saltbe again to let Brine use Chip.",
    "no-chip": "This Saltbe account has no Chip. Brine keeps its own memory.",
    online: "On: sessions use Chip's memory.",
    "vault-offline":
      "Your chip-vault is offline: start it on the computer that keeps your notes. Until then sessions have no memory.",
    unreachable: "Chip's server cannot be reached right now. Until then sessions have no memory.",
    checking: "On: checking Chip…",
  };
  const warn = state === "vault-offline" || state === "unreachable" || state === "no-chip";
  return (
    <section className="card p-5" aria-label="Chip">
      <div className="flex flex-wrap items-center gap-3">
        <span className="c-chip">
          <Icon name="chip" size={22} />
        </span>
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
      {state === "no-chip" && st.account_page ? (
        <a
          className="link mt-2 inline-block text-[12px]"
          href={st.account_page}
          target="_blank"
          rel="noopener noreferrer"
        >
          Your Saltbe account
        </a>
      ) : null}
      {st.active && st.url ? (
        <a className="btn sm mt-3" href={st.url} target="_blank" rel="noopener noreferrer">
          <Icon name="ext" size={14} /> Open Chip
        </a>
      ) : null}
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
