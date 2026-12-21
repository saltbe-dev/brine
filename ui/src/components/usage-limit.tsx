import { useState } from "react";
import type { ChatCLI, ChatOverview } from "../lib/chat";
import { locale } from "../lib/i18n";
import { navigate } from "../lib/router";
import { CLI_COLOR } from "./cli-cube";
import { Icon } from "./icons";
import { LocalModelPicker } from "./local-ai";

export const CLI_NAME: Record<ChatCLI, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  antigravity: "Antigravity",
  local: "Local (beta)",
};

/** When a limit ends: the time today, else with the day. "" once it has ended. */
export function backAt(resetsAt: number | undefined, now = Date.now()): string {
  if (!resetsAt || resetsAt <= now) return "";
  const at = new Date(resetsAt);
  const time: Intl.DateTimeFormatOptions = { hour: "numeric", minute: "2-digit" };
  return at.toDateString() === new Date(now).toDateString()
    ? at.toLocaleTimeString(locale, time)
    : at.toLocaleString(locale, { weekday: "short", month: "short", day: "numeric", ...time });
}

/** What a conversation stopped on cli can go on with: connected, and not at its own limit. */
export function goOnWith(cli: ChatCLI, clis: ChatOverview["clis"]): ChatOverview["clis"] {
  return clis.filter((c) => c.id !== cli && c.connected && !c.limited);
}

/** In a reply that stopped at the usage limit: says so, and asks what to go on with. */
export function UsageLimit({
  cli,
  resetsAt,
  clis,
  onContinue,
  onRetry,
}: {
  cli: ChatCLI;
  resetsAt?: number;
  clis: ChatOverview["clis"];
  /** Undefined when there is nothing to choose here (an older reply, a view-only device). */
  onContinue?: (cli: ChatCLI, model?: string) => Promise<void>;
  onRetry?: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [local, setLocal] = useState(false);
  const [model, setModel] = useState("");
  const back = backAt(resetsAt);
  const others = goOnWith(cli, clis);
  const go = (c: ChatCLI, m?: string) => {
    if (!onContinue || busy) return;
    setBusy(true);
    void onContinue(c, m).finally(() => setBusy(false));
  };
  return (
    <div className="chat-limit" role="group" aria-label="Usage limit">
      <p className="flex items-start gap-2">
        <Icon name="clock" size={14} />
        <span className="min-w-0 flex-1">
          <b>{CLI_NAME[cli]} reached its usage limit.</b> {back ? <>It works again from {back}.</> : null}
        </span>
      </p>
      {onContinue ? (
        <>
          <p className="sub">
            {others.length
              ? "Choose what to go on with. It gets this conversation and carries on from where the work stopped."
              : "Connect another account to go on now, or wait for the limit to end."}
          </p>
          <div className="flex flex-wrap gap-2">
            {others.map((c, i) => (
              <button
                key={c.id}
                type="button"
                className={i === 0 ? "btn sm primary" : "btn sm"}
                disabled={busy}
                onClick={() => (c.id === "local" ? setLocal(true) : go(c.id))}
              >
                <i className="dot" style={{ background: CLI_COLOR[c.id] }} aria-hidden /> Continue with {CLI_NAME[c.id]}
              </button>
            ))}
            {others.length ? null : (
              <button type="button" className="btn sm primary" onClick={() => navigate("/settings/accounts")}>
                Open Accounts
              </button>
            )}
            {onRetry ? (
              <button type="button" className="btn sm ghost" disabled={busy} onClick={onRetry}>
                <Icon name="refresh" size={13} /> Retry
              </button>
            ) : null}
          </div>
          {local ? (
            <div className="space-y-2">
              <LocalModelPicker
                purpose="chat"
                value={model}
                onChange={setModel}
                onSettings={() => navigate("/settings/local-ai")}
              />
              <button
                type="button"
                className="btn sm primary"
                disabled={busy || !model}
                onClick={() => go("local", model)}
              >
                Continue
              </button>
            </div>
          ) : null}
        </>
      ) : null}
    </div>
  );
}
