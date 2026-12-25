// Brine's chat: conversations with Brine itself. Replies stream from
// /api/v1/chat/{id}/live as JSON lines, each the whole reply so far.
import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "./api";
import { useFeed, useFeedEvent } from "./feed";
import type { Session } from "./sessions";

/** "local" is Claude Code with a local model (local AI, beta). */
export type ChatCLI = "claude" | "codex" | "gemini" | "antigravity" | "local";

export interface ChatPart {
  /** file: something the person attached; only its name is kept. */
  /** mode: a tool picked in the Tools menu (name). */
  type: "text" | "tool" | "file" | "mode";
  text?: string;
  id?: string;
  name?: string;
  input?: string;
  status?: "running" | "done" | "error";
  output?: string;
}

export interface ChatMessage {
  id: string;
  thread_id: string;
  role: "user" | "assistant";
  parts: ChatPart[];
  error?: string;
  /** Which CLI wrote this reply (absent in old ones). */
  cli?: ChatCLI;
  /** It stopped at the CLI's usage limit, until resets_at (unix ms) if known. */
  limited?: boolean;
  resets_at?: number;
  /** Only while it runs: the CLI is trying again at a rate limit. */
  retry?: { attempt: number; max?: number };
  created_at: number;
}

export interface ChatThread {
  id: string;
  title: string;
  cli: ChatCLI;
  /** The local model of a "local" conversation. */
  model?: string;
  created_at: number;
  updated_at: number;
}

export interface ChatOverview {
  enabled: boolean;
  /** limited: at its usage limit, until resets_at (unix ms) if known. */
  clis: { id: ChatCLI; name: string; connected: boolean; limited?: boolean; resets_at?: number }[];
  default: ChatCLI | "";
  threads: ChatThread[];
  running: string[];
}

/** What the person can ask Brine to do with a message (the chat's Tools menu). */
export type ChatTool = "web" | "think" | "research" | "session" | "design";

async function send<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const j = (await res.json().catch(() => ({}))) as T & { error?: string };
  if (!res.ok) throw new ApiError(j.error ?? `HTTP ${res.status}`, res.status);
  return j;
}

export const chatApi = {
  overview: () => send<ChatOverview>("GET", "/api/v1/chat"),
  thread: (id: string) =>
    send<{ thread: ChatThread; messages: ChatMessage[]; running: boolean }>(
      "GET",
      `/api/v1/chat/${encodeURIComponent(id)}`,
    ),
  /** model: the local model of a new "local" conversation; tools: picked in the Tools menu. */
  send: (text: string, thread?: string, cli?: ChatCLI, files: string[] = [], model?: string, tools: ChatTool[] = []) =>
    send<{ thread: ChatThread; user: ChatMessage; assistant: ChatMessage }>("POST", "/api/v1/chat", {
      text,
      ...(thread ? { thread } : {}),
      ...(cli ? { cli } : {}),
      ...(files.length ? { files } : {}),
      ...(model ? { model } : {}),
      ...(tools.length ? { tools } : {}),
    }),
  /** Goes on with the last message through another CLI. */
  continue: (id: string, cli: ChatCLI, files: string[] = [], model?: string) =>
    send<{ thread: ChatThread; assistant: ChatMessage }>("POST", `/api/v1/chat/${encodeURIComponent(id)}/continue`, {
      cli,
      ...(files.length ? { files } : {}),
      ...(model ? { model } : {}),
    }),
  stop: (id: string) => send<{ ok: boolean }>("POST", `/api/v1/chat/${encodeURIComponent(id)}/stop`),
  remove: (id: string) => send<{ ok: boolean }>("DELETE", `/api/v1/chat/${encodeURIComponent(id)}`),
  machine: () => send<Session>("POST", "/api/v1/chat/machine"),
};

/** Reads a live reply until it ends; onMessage gets each update. */
export async function followReply(
  thread: string,
  onMessage: (m: ChatMessage) => void,
  signal: AbortSignal,
): Promise<void> {
  const res = await fetch(`/api/v1/chat/${encodeURIComponent(thread)}/live`, {
    credentials: "same-origin",
    signal,
  });
  if (!res.ok || !res.body) throw new ApiError(`HTTP ${res.status}`, res.status);
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    let nl: number;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).trim();
      buf = buf.slice(nl + 1);
      if (!line) continue;
      const ev = JSON.parse(line) as { message?: ChatMessage; done?: boolean };
      if (ev.message) onMessage({ ...ev.message, parts: ev.message.parts ?? [] });
      if (ev.done) return;
    }
  }
}

export function useChatOverview(): { data: ChatOverview | null; reload: () => void } {
  const [data, setData] = useState<ChatOverview | null>(null);
  const reload = useCallback(() => {
    chatApi
      .overview()
      .then(setData)
      .catch(() => {});
  }, []);
  const { connected } = useFeed();
  useEffect(() => {
    if (connected) reload();
  }, [connected, reload]);
  useEffect(reload, [reload]);
  useFeedEvent("chat.changed", reload);
  return { data, reload };
}

// What Send returned, shown at once when the page moves to the new
// conversation (instead of a blank screen until it loads).
let primed: { thread: ChatThread; messages: ChatMessage[] } | null = null;
export function primeThread(thread: ChatThread, messages: ChatMessage[]): void {
  primed = { thread, messages };
}

/** One conversation, kept live while Brine answers. */
export function useThread(id: string | null, onError: (m: string) => void) {
  const [thread, setThread] = useState<ChatThread | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [running, setRunning] = useState(false);
  const [loading, setLoading] = useState(false);
  const following = useRef<AbortController | null>(null);
  const idRef = useRef(id);
  idRef.current = id;

  const upsert = useCallback((m: ChatMessage) => {
    setMessages((list) => {
      const i = list.findIndex((x) => x.id === m.id);
      if (i < 0) return [...list, m];
      const next = list.slice();
      next[i] = m;
      return next;
    });
  }, []);

  const load = useCallback(
    (tid: string) =>
      chatApi.thread(tid).then((r) => {
        if (idRef.current !== tid) return r;
        setThread(r.thread);
        setMessages(r.messages);
        setRunning(r.running);
        return r;
      }),
    [],
  );

  const follow = useCallback(
    (tid: string) => {
      if (following.current) return;
      const ac = new AbortController();
      following.current = ac;
      setRunning(true);
      followReply(tid, (m) => idRef.current === tid && upsert(m), ac.signal)
        .catch(() => {})
        .finally(() => {
          if (following.current === ac) following.current = null;
          if (idRef.current === tid && !ac.signal.aborted) void load(tid).catch(() => {});
        });
    },
    [load, upsert],
  );

  useEffect(() => {
    following.current?.abort();
    following.current = null;
    const seed = primed && primed.thread.id === id ? primed : null;
    primed = null;
    setThread(seed?.thread ?? null);
    setMessages(seed?.messages ?? []);
    setRunning(!!seed);
    if (!id) return;
    setLoading(true);
    load(id)
      .then((r) => {
        if (r.running) follow(id);
      })
      .catch((e: Error) => onError(e.message))
      .finally(() => setLoading(false));
    return () => {
      following.current?.abort();
      following.current = null;
    };
  }, [id, load, follow, onError]);

  // Another device may have asked something in this conversation.
  useFeedEvent(
    "chat.changed",
    useCallback(
      (d: unknown) => {
        const tid = (d as { thread?: string })?.thread;
        if (!tid || tid !== idRef.current || following.current) return;
        void load(tid)
          .then((r) => r.running && follow(tid))
          .catch(() => {});
      },
      [load, follow],
    ),
  );

  return { thread, messages, running, loading, setThread, setMessages, upsert, follow };
}

/**
 * The sessions a conversation's tool calls named, in the order they first
 * came up. A name counts only as a whole word, so api-1 does not match api-10.
 */
export function sessionsIn<T extends { name: string }>(messages: ChatMessage[], sessions: T[]): T[] {
  const text: string[] = [];
  for (const m of messages)
    for (const p of m.parts) if (p.type === "tool") text.push(`${p.input ?? ""}\n${p.output ?? ""}`);
  const all = text.join("\n");
  const at = (name: string) => {
    const re = new RegExp(`(^|[^A-Za-z0-9_-])${name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?![A-Za-z0-9_-])`);
    const m = re.exec(all);
    return m ? m.index : -1;
  };
  return sessions
    .map((s) => ({ s, i: at(s.name) }))
    .filter((x) => x.i >= 0)
    .sort((a, b) => a.i - b.i)
    .map((x) => x.s);
}

/** A reply that failed because the CLI has no account signed in ("Not logged in · Please run /login"). */
export function isSignedOutError(msg: string): boolean {
  return /not logged in|please run \/login|invalid api key|please (log|sign) ?in/i.test(msg);
}
