// Approvals and the agent's settings, kept fresh by the event feed.
import { useCallback, useEffect, useState } from "react";
import { api, type Address, type AgentInfo, type Approval, type AuditEntry, type Digest, type Plan } from "./api";
import { useFeed, useFeedEvent } from "./feed";

export function usePendingApprovals(): { list: Approval[]; reload: () => void } {
  const [list, setList] = useState<Approval[]>([]);
  const reload = useCallback(() => {
    api
      .approvals("pending")
      .then(setList)
      .catch(() => {});
  }, []);
  // (re)load whenever the feed (re)connects: events may have been missed
  const { connected } = useFeed();
  useEffect(() => {
    if (connected) reload();
  }, [connected, reload]);
  useFeedEvent("approval.requested", reload);
  useFeedEvent("approval.decided", reload);
  return { list, reload };
}

export function useAgentInfo(): { info: AgentInfo | null; set: (i: AgentInfo) => void } {
  const [info, set] = useState<AgentInfo | null>(null);
  const load = useCallback(() => {
    api
      .agent()
      .then(set)
      .catch(() => {});
  }, []);
  useEffect(load, [load]);
  useFeedEvent("approval.requested", load);
  useFeedEvent("approval.decided", load);
  // The mode changed on another device.
  useFeedEvent(
    "audit.added",
    useCallback(
      (d: unknown) => {
        if ((d as AuditEntry).action === "set_autonomy") load();
      },
      [load],
    ),
  );
  return { info, set };
}

/** The plan Autopilot follows (null: none), kept fresh by the feed. */
export function usePlan(): { plan: Plan | null; loaded: boolean; set: (p: Plan | null) => void } {
  const [plan, set] = useState<Plan | null>(null);
  const [loaded, setLoaded] = useState(false);
  const load = useCallback(() => {
    api
      .plan()
      .then((r) => {
        set(r.plan);
        setLoaded(true);
      })
      .catch(() => {});
  }, []);
  const { connected } = useFeed();
  useEffect(() => {
    if (connected) load();
  }, [connected, load]);
  useFeedEvent("plan.updated", load);
  return { plan, loaded, set };
}

/** "While you were away": reloaded when something is audited. */
export function useDigest(): { digest: Digest | null; reload: () => void } {
  const [digest, set] = useState<Digest | null>(null);
  const reload = useCallback(() => {
    api
      .digest()
      .then(set)
      .catch(() => {});
  }, []);
  const { connected } = useFeed();
  useEffect(() => {
    if (connected) reload();
  }, [connected, reload]);
  useFeedEvent("audit.added", reload);
  useFeedEvent("approval.requested", reload);
  useFeedEvent("approval.decided", reload);
  return { digest, reload };
}

/** Human words for an audit or approval action. */
export const ACTION_LABEL: Record<string, string> = {
  add_project: "Add project",
  create_session: "Start session",
  send_input: "Type into session",
  give_file: "Give a file to session",
  stop_session: "Stop session",
  trash_session: "Trash session",
  publish_branch: "Publish branch",
  host_exec: "Run on this computer",
  approve: "Approved",
  deny: "Denied",
  set_autonomy: "Autonomy changed",
  set_default_push: "Default-branch pushes",
  set_project_rule: "Project rule",
  take_over: "Took over",
  hand_back: "Handed back",
  rotate_mcp_token: "New MCP token",
  set_plan: "Replace plan",
  update_step: "Mark plan step",
  queue_task: "Queue task",
  approve_task: "Approve task",
  ask_task_changes: "Ask for changes",
  discard_task: "Discard task",
  set_task_push: "Task publishing",
  clear_plan: "Clear plan",
  undo: "Undo answer",
  mcp_connect: "Computer asks to connect",
  mcp_disconnect: "Computer disconnected",
  gunter_call: "Gunter holds a call",
};

export type RemoteCLI = "claude" | "codex" | "gemini";

/**
 * The address a CLI on another computer should use: the HTTPS one this page
 * was opened with, or else Brine's best HTTPS address. Undefined when there
 * is none (plain HTTP would expose the sign-in). private: on Tailscale.
 */
export function remoteBase(
  origin: string,
  addresses: Pick<Address, "kind" | "url" | "secure">[],
): { url: string; private: boolean } | undefined {
  const isPrivate = (u: string) =>
    addresses.some((a) => a.url === u && a.kind === "tailscale") || /\.ts\.net$/i.test(new URL(u).hostname);
  if (origin.startsWith("https://")) return { url: origin, private: isPrivate(origin) };
  const best = addresses.find((a) => a.secure && a.url.startsWith("https://"));
  return best ? { url: best.url.replace(/\/+$/, ""), private: isPrivate(best.url) } : undefined;
}

/**
 * Gemini CLI refuses to sign in to a server on a private network (Tailscale's
 * 100.64.0.0/10) unless that server's oauth.allowPrivateNetwork is on, and
 * `gemini mcp add` has no flag for it. Same text as cmd/brine/mcpremote.go.
 */
const GEMINI_PRIVATE =
  `node -e "const p=require('path').join(require('os').homedir(),'.gemini','settings.json'),fs=require('fs'),` +
  `s=JSON.parse(fs.readFileSync(p,'utf8'));s.mcpServers.brine.oauth={...s.mcpServers.brine.oauth,allowPrivateNetwork:true};` +
  `fs.writeFileSync(p,JSON.stringify(s,null,2))"`;

/**
 * The line that connects a CLI on another computer to this Brine, over
 * HTTPS with a sign-in. Claude Code refuses a name it already has, so its
 * line removes the old one first; the others replace it. It signs in too. Kept in step with
 * remoteLine in cmd/brine/mcpremote.go.
 */
export function remoteLine(cli: RemoteCLI, base: string, isPrivate = false): string {
  const url = `${base.replace(/\/+$/, "")}/mcp`;
  switch (cli) {
    case "claude":
      return `claude mcp remove --scope user brine; claude mcp add --scope user --transport http brine ${url}; claude mcp login brine`;
    case "codex":
      return `codex mcp add brine --url ${url}`;
    case "gemini":
      return `gemini mcp add --scope user --transport http brine ${url}` + (isPrivate ? ` && ${GEMINI_PRIVATE}` : "");
  }
}
