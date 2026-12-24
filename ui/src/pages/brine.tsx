import { cn } from "../brand";
import {
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import {
  chatApi,
  isSignedOutError,
  sessionsIn,
  primeThread,
  useChatOverview,
  useThread,
  type ChatCLI,
  type ChatMessage,
  type ChatOverview,
  type ChatPart,
  type ChatThread,
} from "../lib/chat";
import { addChatFile, filesIn, pickFiles } from "../lib/files";
import { dock, useDock } from "../lib/brine-dock";
import { useFeed } from "../lib/feed";
import { parseMarkdown, type Block, type Inline } from "../lib/markdown";
import { locale, t } from "../lib/i18n";
import { useReadOnly } from "../lib/me";
import { navigate, type Route } from "../lib/router";
import { AGENT_PROJECT, phaseOf, type Phase, type Session } from "../lib/sessions";
import { BrineCube, CLI_COLOR } from "../components/cli-cube";
import { InlineApprovals, ModeSwitch } from "../components/agent";
import { AutopilotSummary, PlanPanel, StopAutopilot } from "../components/autopilot";
import { CopyLabel, copyTitle } from "../components/copy";
import { Icon } from "../components/icons";
import { useChipActive } from "../components/chip";
import { Calling, callsChip, chipDone, useCallingLinger } from "../components/mascot";
import { useCopy } from "../lib/use-copy";
import { BetaTag, LocalModelPicker } from "../components/local-ai";
import { MenuButton } from "../components/menu";
import { Sheet } from "../components/sheet";
import { Sidebar } from "../components/shell";
import { CLI_NAME, UsageLimit } from "../components/usage-limit";

// The shell tab needs xterm.js: load it only when opened.
const MachineShell = lazy(() => import("./terminal").then((m) => ({ default: m.MachineShell })));

/** Tracks the visual viewport so the composer sits above the phone keyboard. */
function useViewportHeight(): number | null {
  const [h, setH] = useState<number | null>(null);
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const on = () => {
      setH(vv.height);
      window.scrollTo(0, 0);
    };
    on();
    vv.addEventListener("resize", on);
    return () => vv.removeEventListener("resize", on);
  }, []);
  return h;
}

const touch = typeof matchMedia !== "undefined" && matchMedia("(pointer: coarse)").matches;

function ago(ms: number): string {
  const s = Math.max(0, (Date.now() - ms) / 1000);
  if (s < 60) return t("now");
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  if (s < 7 * 86400) return `${Math.floor(s / 86400)}d`;
  return new Date(ms).toLocaleDateString(locale, { month: "short", day: "numeric" });
}

export function BrinePage({
  route,
  onError,
}: {
  route: Extract<Route, { name: "brine" }>;
  onError: (m: string) => void;
}) {
  const height = useViewportHeight();
  const { data: ov } = useChatOverview();
  const [sheet, setSheet] = useState(false);
  const chat = useThread(route.tab === "chat" ? route.thread : null, onError);
  const cli = chat.thread?.cli;

  const sub =
    route.tab === "shell"
      ? "Brine's machine · the container its chat runs in"
      : cli
        ? `Talks through ${CLI_NAME[cli]} · acts only through Brine's tools`
        : "Your sessions' conductor · acts only through Brine's tools";

  return (
    <div className="tank flex gap-2.5 lg:p-2.5" style={{ height: height ? `${height}px` : "100dvh" }}>
      <aside className="side hidden w-[264px] shrink-0 lg:flex" aria-label="Sidebar">
        <Sidebar route={route} onError={onError} />
      </aside>
      <section className="brine-panel flex min-w-0 flex-1 flex-col overflow-hidden lg:rounded-[var(--r-xl)] lg:border lg:border-[var(--line)]">
        <header className="pt-safe relative z-10 flex min-h-[56px] shrink-0 items-center gap-2 border-b border-[var(--line)] px-2 lg:px-4">
          <button
            type="button"
            onClick={() => navigate("/")}
            className="icon-btn lg:hidden"
            aria-label="Back to sessions"
            style={{ width: 36, height: 36 }}
          >
            <Icon name="chev-l" size={18} />
          </button>
          <span className={cn("brine-mark", chat.running && "busy")}>
            <BrineCube size={24} />
          </span>
          <div className="min-w-0 flex-1 leading-tight">
            <h1 className="trunc text-[15px] font-semibold tracking-tight text-[var(--t1)]">
              {route.tab === "chat" && chat.thread ? chat.thread.title || "Brine" : "Brine"}
            </h1>
            <p className="trunc text-[11px] text-[var(--t3)]">{sub}</p>
          </div>
          <div className="hidden md:block">
            <ModeSwitch onError={onError} />
          </div>
          <StopAutopilot onError={onError} />
          <div className="seg" role="group" aria-label="Chat or shell">
            <button
              type="button"
              aria-pressed={route.tab === "chat"}
              onClick={() => navigate(route.thread ? `/brine/c/${encodeURIComponent(route.thread)}` : "/brine", true)}
            >
              <Icon name="chat" size={14} /> <span className="hidden sm:inline">Chat</span>
            </button>
            <button type="button" aria-pressed={route.tab === "shell"} onClick={() => navigate("/brine/shell", true)}>
              <Icon name="term" size={14} /> <span className="hidden sm:inline">Shell</span>
            </button>
          </div>
          <button
            type="button"
            className="icon-btn xl:hidden"
            aria-label="Conversations"
            title="Conversations"
            onClick={() => setSheet(true)}
          >
            <Icon name="layers" size={16} />
          </button>
          <button
            type="button"
            className="icon-btn"
            aria-label="New chat"
            title="New chat"
            onClick={() => navigate("/brine")}
          >
            <Icon name="plus" size={17} />
          </button>
        </header>
        <div key={route.tab} className="view-in flex min-h-0 flex-1 flex-col">
          {route.tab === "shell" ? (
            <MachineView onError={onError} />
          ) : (
            <ChatView
              key={route.thread ?? "new"}
              ov={ov}
              chat={chat}
              threadId={route.thread}
              onThread={(id) => navigate(`/brine/c/${encodeURIComponent(id)}`)}
              onError={onError}
            />
          )}
        </div>
      </section>
      <aside className="side hidden w-[272px] shrink-0 flex-col xl:flex" aria-label="Conversations">
        <div className="-mx-1 mb-2 max-h-[60%] shrink-0 overflow-auto empty:hidden">
          <PlanPanel onError={onError} />
        </div>
        {route.tab === "chat" ? <InThisConversation messages={chat.messages} /> : null}
        <ThreadList
          ov={ov}
          current={route.thread}
          onOpen={(id) => navigate(`/brine/c/${encodeURIComponent(id)}`, route.thread !== null)}
          onDeleted={(id) => id === route.thread && navigate("/brine", true)}
          onError={onError}
        />
      </aside>
      {sheet ? (
        <Sheet title="Conversations" onClose={() => setSheet(false)}>
          <div className="-mx-2 max-h-[60vh] overflow-auto pb-2">
            <ThreadList
              ov={ov}
              current={route.thread}
              onOpen={(id) => {
                setSheet(false);
                navigate(`/brine/c/${encodeURIComponent(id)}`, route.thread !== null);
              }}
              onDeleted={(id) => id === route.thread && navigate("/brine", true)}
              onError={onError}
              bare
            />
          </div>
        </Sheet>
      ) : null}
    </div>
  );
}

export function ThreadList({
  ov,
  current,
  onOpen,
  onDeleted,
  onError,
  bare,
}: {
  ov: ChatOverview | null;
  current: string | null;
  onOpen: (id: string) => void;
  onDeleted: (id: string) => void;
  onError: (m: string) => void;
  bare?: boolean;
}) {
  const readOnly = useReadOnly();
  const running = new Set(ov?.running ?? []);
  const threads = ov?.threads ?? [];
  const open = (t: ChatThread) => onOpen(t.id);
  return (
    <div className={cn("flex min-h-0 flex-1 flex-col", !bare && "-mx-1")}>
      {!bare ? (
        <div className="flex h-8 items-center gap-2 px-2.5">
          <span className="label">Conversations</span>
          <span className="mono ml-auto text-[11px] text-[var(--t4)]">{threads.length || ""}</span>
        </div>
      ) : null}
      {threads.length === 0 ? (
        <p className="sub px-2.5 py-3">Nothing yet. What you ask Brine stays here.</p>
      ) : (
        <ul className="space-y-0.5 overflow-auto">
          {threads.map((t, i) => (
            <li key={t.id} className="list-item-in group relative" style={{ "--i": i } as CSSProperties}>
              <button
                type="button"
                aria-current={t.id === current ? "page" : undefined}
                onClick={() => open(t)}
                className={cn(
                  "flex w-full items-start gap-2.5 rounded-[var(--r-md)] px-2.5 py-2 pr-9 text-left transition-colors hover:bg-[rgb(var(--ink)/0.05)]",
                  t.id === current && "bg-[rgb(var(--ink)/0.08)] shadow-[var(--edge)]",
                )}
              >
                <i
                  className={cn("mt-[6px] size-1.5 shrink-0 rounded-full", running.has(t.id) && "thread-live")}
                  style={{ background: CLI_COLOR[t.cli] }}
                />
                <span className="min-w-0 flex-1 leading-tight">
                  <span className="line-clamp-2 block text-[13px] text-[var(--t1)]">{t.title || "Untitled"}</span>
                  <span className="mt-0.5 block text-[11px] text-[var(--t4)]">
                    {running.has(t.id) ? <span className="c-green">answering…</span> : ago(t.updated_at)} ·{" "}
                    {CLI_NAME[t.cli]}
                  </span>
                </span>
              </button>
              {readOnly ? null : (
                <span className="absolute top-1.5 right-1 opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100 max-lg:opacity-60">
                  <MenuButton
                    label={`Conversation ${t.title}`}
                    size={26}
                    items={[
                      {
                        label: "Delete conversation",
                        icon: "trash",
                        danger: true,
                        onSelect: () =>
                          void chatApi
                            .remove(t.id)
                            .then(() => onDeleted(t.id))
                            .catch((e: Error) => onError(e.message)),
                      },
                    ]}
                  />
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

const SUGGESTIONS = [
  { icon: "spark", text: "What is running right now, and is anything waiting on me?" },
  { icon: "plus", text: "Start a Claude Code session on my project and have it fix the failing tests." },
  { icon: "layers", text: "Summarize what each session did today." },
  { icon: "branch", text: "Publish the branches that are ready and tell me what changed." },
] as const;

export function ChatView({
  ov,
  chat,
  threadId,
  onThread,
  onError,
  narrow,
}: {
  ov: ChatOverview | null;
  chat: ReturnType<typeof useThread>;
  threadId: string | null;
  /** A new conversation started: show it. */
  onThread: (id: string) => void;
  onError: (m: string) => void;
  /** In the side panel. */
  narrow?: boolean;
}) {
  const readOnly = useReadOnly();
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  const [files, setFiles] = useState<File[]>([]);
  const [pick, setPick] = useState<ChatCLI | "">("");
  const [model, setModel] = useState("");
  const cli: ChatCLI | "" = chat.thread?.cli ?? (pick || ov?.default || "");
  const connected = ov?.clis.filter((c) => c.connected) ?? [];
  const scroller = useRef<HTMLDivElement>(null);
  const chipOn = useChipActive();
  const stick = useRef(true);

  const last = chat.messages[chat.messages.length - 1];
  const lastSig = last ? `${last.id}:${JSON.stringify(last.parts).length}:${last.error ?? ""}` : "";
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [lastSig, chat.messages.length]);
  const onScroll = () => {
    const el = scroller.current;
    if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  };

  const submit = useCallback(
    async (text: string, attached: File[] = []) => {
      text = text.trim();
      if ((!text && !attached.length) || sending || chat.running || readOnly) return;
      const local = !threadId && cli === "local";
      if (local && !model) return onError("Choose a local model first.");
      setSending(true);
      stick.current = true;
      try {
        const paths = await Promise.all(attached.map(addChatFile));
        const r = await chatApi.send(
          text,
          threadId ?? undefined,
          threadId ? undefined : cli || undefined,
          paths,
          local ? model : undefined,
        );
        setDraft("");
        setFiles([]);
        lastSent = { id: r.user.id, files: attached };
        if (!threadId) {
          primeThread(r.thread, [r.user, r.assistant]);
          onThread(r.thread.id);
        } else {
          chat.upsert(r.user);
          chat.upsert(r.assistant);
          chat.follow(threadId);
        }
      } catch (e) {
        onError((e as Error).message);
      } finally {
        setSending(false);
      }
    },
    [sending, chat, readOnly, threadId, cli, model, onError, onThread],
  );

  const goOn = async (to: ChatCLI, localModel?: string) => {
    if (!threadId || chat.running || readOnly) return;
    stick.current = true;
    try {
      const files = filesOf(chat.messages.findLast((m) => m.role === "user")) ?? [];
      const paths = await Promise.all(files.map(addChatFile));
      const r = await chatApi.continue(threadId, to, paths, localModel);
      chat.setThread(r.thread);
      chat.upsert(r.assistant);
      chat.follow(threadId);
    } catch (e) {
      onError((e as Error).message);
    }
  };

  const stop = () => {
    if (threadId) chatApi.stop(threadId).catch((e: Error) => onError(e.message));
  };

  if (ov && !ov.enabled)
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <div className="note bad max-w-md">
          <Icon name="warn" size={16} />
          <span>Brine's chat needs the MCP endpoint. Start Brine without --mcp-listen=off.</span>
        </div>
      </div>
    );

  const empty = !threadId && chat.messages.length === 0;
  return (
    <>
      <div ref={scroller} onScroll={onScroll} className="scroll relative">
        {narrow ? null : <AutopilotSummary onError={onError} idle={empty} />}
        {empty ? (
          <Welcome
            onPick={(t) => void submit(t)}
            disabled={readOnly || connected.length === 0}
            noAccount={!!ov && connected.length === 0}
            narrow={narrow}
          />
        ) : (
          <div className={cn("mx-auto flex w-full max-w-[760px] flex-col gap-6 px-4 pt-6 pb-10", !narrow && "lg:px-6")}>
            {chat.loading && chat.messages.length === 0 ? <p className="sub py-10 text-center">Loading…</p> : null}
            {chat.messages.map((m, i) =>
              m.role === "user" ? (
                <UserBubble key={m.id} m={m} />
              ) : (
                <BrineReply
                  key={m.id}
                  m={m}
                  chipOn={chipOn}
                  movedTo={movedTo(chat.messages, i)}
                  clis={ov?.clis ?? []}
                  onContinue={i === chat.messages.length - 1 && !readOnly ? goOn : undefined}
                  live={chat.running && i === chat.messages.length - 1}
                  onRetry={
                    i === chat.messages.length - 1 && m.error && !readOnly && filesOf(chat.messages[i - 1])
                      ? () => {
                          const q = chat.messages[i - 1];
                          void submit(q?.parts.find((p) => p.type === "text")?.text ?? "", filesOf(q));
                        }
                      : undefined
                  }
                />
              ),
            )}
            <InlineApprovals onError={onError} />
          </div>
        )}
      </div>
      {cli === "local" ? (
        <div className={cn("mx-auto w-full max-w-[760px] shrink-0 px-3 pb-2", !narrow && "lg:px-6")}>
          {chat.thread ? (
            <LocalChatNote model={chat.thread.model} />
          ) : (
            <LocalModelPicker
              purpose="chat"
              value={model}
              onChange={setModel}
              onSettings={() => navigate("/settings/local-ai")}
            />
          )}
        </div>
      ) : null}
      <Composer
        value={draft}
        onChange={setDraft}
        onSend={() => void submit(draft, files)}
        files={files}
        onFiles={setFiles}
        onStop={stop}
        running={chat.running}
        sending={sending}
        readOnly={readOnly}
        cli={cli}
        fixedCLI={!!chat.thread}
        clis={ov?.clis ?? []}
        onPickCLI={setPick}
        narrow={narrow}
      />
    </>
  );
}

/** Above a local conversation: it is a beta, and answers are worse. */
export function LocalChatNote({ model }: { model?: string }) {
  return (
    <div className="note" role="note">
      <Icon name="warn" size={15} />
      <span>
        <BetaTag /> Experimental: this conversation runs on a local model
        {model ? <span className="mono"> {model}</span> : null}. Its answers are much worse than Claude&rsquo;s, and it
        can get Brine&rsquo;s tools wrong: check what it does before you approve.
      </span>
    </div>
  );
}

function Welcome({
  onPick,
  disabled,
  noAccount,
  narrow,
}: {
  onPick: (t: string) => void;
  disabled: boolean;
  noAccount: boolean;
  narrow?: boolean;
}) {
  return (
    <div
      className={cn(
        "mx-auto flex min-h-full w-full max-w-[680px] flex-col justify-center px-5 py-10",
        narrow && "brine-narrow",
      )}
    >
      <div className="brine-hero">
        <span className="brine-orb">
          <BrineCube size={52} />
        </span>
        <h2 className="mt-6 text-[26px] leading-[1.15] font-medium tracking-[-0.025em] text-[var(--t1)] sm:text-[30px]">
          What should your sessions
          <br />
          get done?
        </h2>
        <p className="mt-3 max-w-[460px] text-[13.5px] leading-relaxed text-[var(--t3)]">
          Brine starts and watches your coding sessions, hands them instructions, and tells you what changed. It doesn't
          write code itself: the sessions do.
        </p>
      </div>
      {noAccount ? (
        <div className="note mt-7">
          <Icon name="key" size={16} />
          <span>
            Connect Claude Code, Codex, Gemini CLI or Antigravity so Brine can answer.{" "}
            <button type="button" className="link" onClick={() => navigate("/settings/accounts")}>
              Open Accounts
            </button>
          </span>
        </div>
      ) : null}
      <div className={cn("mt-8 grid gap-2", !narrow && "sm:grid-cols-2")}>
        {SUGGESTIONS.map((s, i) => (
          <button
            key={s.text}
            type="button"
            disabled={disabled}
            onClick={() => onPick(s.text)}
            className="suggest"
            style={{ animationDelay: `${40 + i * 35}ms` }}
          >
            <Icon name={s.icon} size={15} />
            <span>{s.text}</span>
          </button>
        ))}
      </div>
    </div>
  );
}

// The files of the last message, for Retry: Brine's copies are gone by then.
let lastSent: { id: string; files: File[] } | null = null;

/** The files to send again with a message; undefined when this page no longer has them. */
function filesOf(m?: ChatMessage): File[] | undefined {
  if (m && lastSent?.id === m.id) return lastSent.files;
  return m?.parts.some((p) => p.type === "file") ? undefined : [];
}

function UserBubble({ m }: { m: ChatMessage }) {
  const text = m.parts.map((p) => p.text ?? "").join("");
  const files = m.parts.filter((p) => p.type === "file");
  return (
    <div className="flex flex-col items-end gap-1.5">
      {files.length ? (
        <div className="flex flex-wrap justify-end gap-1.5">
          {files.map((f, i) => (
            <span key={i} className="file-chip">
              <Icon name="file" size={13} /> <span className="trunc">{f.name}</span>
            </span>
          ))}
        </div>
      ) : null}
      {text ? <div className="chat-user">{text}</div> : null}
    </div>
  );
}

/** The CLI reply i came from, when the reply before it came from another. */
function movedTo(messages: ChatMessage[], i: number): ChatCLI | undefined {
  const cli = messages[i]?.cli;
  const before = messages.slice(0, i).findLast((m) => m.role === "assistant")?.cli;
  return cli && before && cli !== before ? cli : undefined;
}

/** One of Brine's replies (exported for its tests). */
export function BrineReply({
  m,
  live,
  chipOn,
  movedTo,
  clis,
  onContinue,
  onRetry,
}: {
  m: ChatMessage;
  live: boolean;
  /** Brine uses Chip now: its memory tools show Chip's mascot. */
  chipOn: boolean;
  movedTo?: ChatCLI;
  clis: ChatOverview["clis"];
  onContinue?: (cli: ChatCLI, model?: string) => Promise<void>;
  onRetry?: () => void;
}) {
  const lastText = useMemo(() => {
    for (let i = m.parts.length - 1; i >= 0; i--) if (m.parts[i]!.type === "text") return i;
    return -1;
  }, [m.parts]);
  const last = m.parts[m.parts.length - 1];
  const waiting = live && (m.parts.length === 0 || last!.type === "tool");
  // Calling Chip already says Brine is waiting on it: no second indicator.
  const callingChip = last?.type === "tool" && last.status === "running" && callsChip(last.name, chipOn);
  return (
    <div className="chat-brine">
      <span className={cn("brine-avatar", live && "busy")} aria-hidden>
        <BrineCube size={18} />
      </span>
      <div className="min-w-0 flex-1 space-y-3">
        {movedTo ? <p className="label">Continued with {CLI_NAME[movedTo]}</p> : null}
        {m.parts.map((p, i) =>
          p.type === "tool" ? (
            <ToolCard key={p.id || i} p={p} chipOn={chipOn} live={live} />
          ) : (
            <Markdown key={i} src={p.text ?? ""} caret={live && i === lastText && !waiting} />
          ),
        )}
        {waiting && !callingChip ? (
          <span className="typing" role="status" aria-label="Brine is working">
            <i />
            <i />
            <i />
          </span>
        ) : null}
        {live && m.retry && m.cli ? (
          <p className="label" role="status">
            {m.retry.max
              ? `${CLI_NAME[m.cli]} is at its rate limit and is trying again (${m.retry.attempt} of ${m.retry.max})`
              : `${CLI_NAME[m.cli]} is at its rate limit and is trying again`}
          </p>
        ) : null}
        {m.limited && m.cli ? (
          <UsageLimit cli={m.cli} resetsAt={m.resets_at} clis={clis} onContinue={onContinue} onRetry={onRetry} />
        ) : m.error ? (
          <div className="chat-error">
            <Icon name="warn" size={14} />
            <span className="min-w-0 flex-1 whitespace-pre-wrap">
              {isSignedOutError(m.error) ? (
                <>
                  No AI account is connected, so Brine cannot answer yet.{" "}
                  <a
                    href="/settings/accounts"
                    className="underline"
                    onClick={(e) => {
                      e.preventDefault();
                      navigate("/settings/accounts");
                    }}
                  >
                    Connect one in Settings → Accounts
                  </a>
                </>
              ) : (
                m.error
              )}
            </span>
            {onRetry && m.error !== "Stopped." ? (
              <button type="button" className="btn sm ghost" onClick={onRetry}>
                <Icon name="refresh" size={13} /> Retry
              </button>
            ) : null}
          </div>
        ) : null}
      </div>
    </div>
  );
}

/** What each of Brine's tools did, in words. */
const TOOL_WORDS: Record<string, [doing: string, done: string]> = {
  list_projects: ["Looking at the projects", "Looked at the projects"],
  list_sessions: ["Looking at the sessions", "Looked at the sessions"],
  session_status: ["Checking a session", "Checked a session"],
  summarize_sessions: ["Summarizing the sessions", "Summarized the sessions"],
  host_info: ["Looking at this computer", "Looked at this computer"],
  create_session: ["Starting a session", "Started a session"],
  send_input: ["Sending instructions", "Sent instructions"],
  give_file: ["Handing over a file", "Handed over a file"],
  read_output: ["Reading a session's screen", "Read a session's screen"],
  wait_for_session: ["Waiting for a session", "Waited for a session"],
  stop_session: ["Stopping a session", "Stopped a session"],
  trash_session: ["Moving a session to the trash", "Moved a session to the trash"],
  publish_branch: ["Publishing a branch", "Published a branch"],
  update_project: ["Updating a project from GitHub", "Updated a project from GitHub"],
  host_exec: ["Running on this computer", "Ran on this computer"],
  get_plan: ["Reading the plan", "Read the plan"],
  set_plan: ["Writing the plan", "Wrote the plan"],
  update_step: ["Marking a plan step", "Marked a plan step"],
  queue_task: ["Queueing a task", "Queued a task"],
  list_tasks: ["Looking at the tasks", "Looked at the tasks"],
  shell: ["Running a command", "Ran a command"],
};

function toolSubject(input: string | undefined): string {
  if (!input || input === "{}") return "";
  try {
    const v = JSON.parse(input) as Record<string, unknown>;
    for (const k of ["session", "name", "project", "command", "id"]) {
      const x = v[k];
      if (typeof x === "string" && x) return x.length > 40 ? x.slice(0, 40) + "…" : x;
    }
  } catch {
    /* plain text */
  }
  return input.length > 40 ? input.slice(0, 40) + "…" : input;
}

function ToolCard({ p, chipOn, live }: { p: ChatPart; chipOn: boolean; live: boolean }) {
  const [open, setOpen] = useState(false);
  const words = TOOL_WORDS[p.name ?? ""];
  // Chip's memory tools, while Chip is on: Chip's mascot says it is called
  // (for a moment at least, as calls to Chip are often quicker than a
  // frame), then rests and says what Chip did.
  const toChip = callsChip(p.name, chipOn);
  const calling = useCallingLinger(p.status === "running", live && toChip);
  if (toChip)
    return (
      <div className="tool-calling">
        <Calling
          title={p.name}
          done={calling ? undefined : chipDone(p.name, p.status === "error")}
          open={open}
          onToggle={() => setOpen(!open)}
        />
        {open ? <ToolBody p={p} /> : null}
      </div>
    );
  const label = words ? words[p.status === "running" ? 0 : 1] : (p.name ?? "tool");
  const subject = toolSubject(p.input);
  return (
    <div className={cn("tool-card", p.status)}>
      <button type="button" className="tool-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="tool-state" aria-hidden>
          {p.status === "running" ? (
            <i className="spin" />
          ) : p.status === "error" ? (
            <Icon name="x" size={11} />
          ) : (
            <Icon name="check" size={11} />
          )}
        </span>
        <span className="trunc">
          {label}
          {p.status === "running" ? "…" : ""}
        </span>
        {subject ? <span className="tool-subject trunc">{subject}</span> : null}
        <span className="flex-1" />
        <Icon name="chev-d" size={13} className={cn("shrink-0 transition-transform", open && "rotate-180")} />
      </button>
      {open ? <ToolBody p={p} /> : null}
    </div>
  );
}

/** A call's name, input and result. */
function ToolBody({ p }: { p: ChatPart }) {
  return (
    <div className="tool-body">
      <p className="label">{p.name}</p>
      {p.input ? <pre>{p.input}</pre> : null}
      {p.output ? (
        <>
          <p className="label mt-2">{p.status === "error" ? "Error" : "Result"}</p>
          <pre>{p.output}</pre>
        </>
      ) : null}
    </div>
  );
}

function renderInline(c: Inline[], key = ""): ReactNode[] {
  return c.map((n, i) => {
    const k = `${key}${i}`;
    switch (n.t) {
      case "text":
        return n.v;
      case "br":
        return <br key={k} />;
      case "b":
        return <strong key={k}>{renderInline(n.c, k)}</strong>;
      case "i":
        return <em key={k}>{renderInline(n.c, k)}</em>;
      case "code":
        return <InlineCode key={k} v={n.v} />;
      case "a":
        return (
          <a key={k} href={n.href} target="_blank" rel="noreferrer noopener" className="link">
            {renderInline(n.c, k)}
          </a>
        );
    }
  });
}

/**
 * Code in a line of the chat (a path, a command): a click copies it, unless
 * the click ends a selection of text.
 */
function InlineCode({ v }: { v: string }) {
  const [state, copy] = useCopy();
  return (
    <code
      className="code copyable"
      data-copy={state === "idle" ? undefined : state === "copied" ? "Copied" : "Not copied"}
      title={copyTitle(state, "Click to copy")}
      onClick={() => {
        if (!window.getSelection()?.isCollapsed) return;
        copy(v);
      }}
    >
      {v}
    </code>
  );
}

function CodeBlock({ lang, v }: { lang: string; v: string }) {
  const [state, copy] = useCopy();
  return (
    <div className="md-pre">
      <div className="md-pre-head">
        <span>{lang || "text"}</span>
        <button type="button" title={copyTitle(state)} onClick={() => copy(v)}>
          <CopyLabel state={state} size={12} />
        </button>
      </div>
      <pre>{v}</pre>
    </div>
  );
}

function renderBlock(b: Block, i: number, caret: ReactNode): ReactNode {
  switch (b.t) {
    case "p":
      return (
        <p key={i}>
          {renderInline(b.c)}
          {caret}
        </p>
      );
    case "h": {
      const H = (["h3", "h3", "h4"] as const)[b.level - 1]!;
      return (
        <H key={i}>
          {renderInline(b.c)}
          {caret}
        </H>
      );
    }
    case "ul":
      return (
        <ul key={i}>
          {b.items.map((it, j) => (
            <li key={j}>
              {renderInline(it)}
              {j === b.items.length - 1 ? caret : null}
            </li>
          ))}
        </ul>
      );
    case "ol":
      return (
        <ol key={i} start={b.start}>
          {b.items.map((it, j) => (
            <li key={j}>
              {renderInline(it)}
              {j === b.items.length - 1 ? caret : null}
            </li>
          ))}
        </ol>
      );
    case "pre":
      return <CodeBlock key={i} lang={b.lang} v={b.v} />;
    case "quote":
      return (
        <blockquote key={i}>
          {renderInline(b.c)}
          {caret}
        </blockquote>
      );
    case "hr":
      return <hr key={i} />;
  }
}

function Markdown({ src, caret }: { src: string; caret?: boolean }) {
  const blocks = useMemo(() => parseMarkdown(src), [src]);
  const c = caret ? <span className="caret" aria-hidden /> : null;
  if (blocks.length === 0) return caret ? <p className="chat-md">{c}</p> : null;
  return <div className="chat-md">{blocks.map((b, i) => renderBlock(b, i, i === blocks.length - 1 ? c : null))}</div>;
}

function AttachedFile({ file, onRemove }: { file: File; onRemove: () => void }) {
  const [url, setUrl] = useState<string | null>(null);
  useEffect(() => {
    if (!file.type.startsWith("image/")) return;
    const u = URL.createObjectURL(file);
    setUrl(u);
    return () => URL.revokeObjectURL(u);
  }, [file]);
  return (
    <li className="file-chip">
      {url ? <img src={url} alt="" /> : <Icon name="file" size={13} />}
      <span className="trunc">{file.name}</span>
      <button type="button" aria-label={`Remove ${file.name}`} onClick={onRemove}>
        <Icon name="x" size={12} />
      </button>
    </li>
  );
}

function Composer({
  value,
  onChange,
  onSend,
  onStop,
  running,
  sending,
  readOnly,
  cli,
  fixedCLI,
  clis,
  onPickCLI,
  files,
  onFiles,
  narrow,
}: {
  value: string;
  onChange: (v: string) => void;
  onSend: () => void;
  onStop: () => void;
  running: boolean;
  sending: boolean;
  readOnly: boolean;
  cli: ChatCLI | "";
  fixedCLI: boolean;
  clis: ChatOverview["clis"];
  onPickCLI: (c: ChatCLI) => void;
  files: File[];
  onFiles: (f: File[]) => void;
  narrow?: boolean;
}) {
  const [over, setOver] = useState(false);
  const add = (more: File[]) => {
    if (more.length && !readOnly) onFiles([...files, ...more].slice(0, 10));
  };
  const ref = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 220)}px`;
  }, [value]);
  useEffect(() => {
    if (!touch) ref.current?.focus();
  }, []);
  const canSend = (!!value.trim() || files.length > 0) && !running && !sending && !readOnly;
  return (
    <div className={cn("pb-safe shrink-0 px-3 pt-1", !narrow && "lg:px-6")}>
      <form
        className={cn("composer relative mx-auto max-w-[760px]", running && "busy")}
        onDragOver={(e) => {
          if (readOnly || !e.dataTransfer.types.includes("Files")) return;
          e.preventDefault();
          setOver(true);
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(e) => {
          const more = filesIn(e.dataTransfer, true);
          setOver(false);
          if (!more.length) return;
          e.preventDefault();
          add(more);
        }}
        onSubmit={(e) => {
          e.preventDefault();
          if (canSend) onSend();
        }}
      >
        {over ? <div className="drop-hint">Drop to attach</div> : null}
        {files.length ? (
          <ul className="flex flex-wrap gap-1.5 px-3 pt-3">
            {files.map((f, i) => (
              <AttachedFile key={i} file={f} onRemove={() => onFiles(files.filter((_, j) => j !== i))} />
            ))}
          </ul>
        ) : null}
        <textarea
          ref={ref}
          onPaste={(e) => {
            const more = filesIn(e.clipboardData);
            if (!more.length) return;
            e.preventDefault();
            add(more);
          }}
          rows={1}
          value={value}
          disabled={readOnly}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing && !touch) {
              e.preventDefault();
              if (canSend) onSend();
            }
          }}
          placeholder={readOnly ? "This device can watch, not type" : running ? "Brine is working…" : "Ask Brine"}
          aria-label="Message Brine"
        />
        <div className="flex items-center gap-2 px-2 pb-2">
          <button
            type="button"
            className="icon-btn"
            aria-label="Attach files"
            title="Attach files. You can also paste a screenshot. Brine removes them once it has answered."
            disabled={readOnly || sending}
            onClick={() => void pickFiles().then(add)}
          >
            <Icon name="plus" size={16} />
          </button>
          {fixedCLI || clis.filter((c) => c.connected).length < 2 ? (
            cli ? (
              <span className="via">
                <i style={{ background: CLI_COLOR[cli] }} /> via {CLI_NAME[cli]}
              </span>
            ) : null
          ) : (
            <label className="via pick">
              <i style={{ background: cli ? CLI_COLOR[cli] : undefined }} />
              <span className="sr-only">Talk through</span>
              <select value={cli} onChange={(e) => onPickCLI(e.target.value as ChatCLI)}>
                {clis
                  .filter((c) => c.connected)
                  .map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.limited ? `via ${c.name} (at its limit)` : `via ${c.name}`}
                    </option>
                  ))}
              </select>
              <Icon name="chev-d" size={12} />
            </label>
          )}
          <span className="flex-1" />
          {!touch && !narrow ? (
            <span className="hidden text-[11px] text-[var(--t4)] sm:inline">
              <span className="kbd">↵</span> send · <span className="kbd">⇧↵</span> new line
            </span>
          ) : null}
          {running ? (
            <button type="button" className="send stop" aria-label="Stop Brine" title="Stop" onClick={onStop}>
              <Icon name="stop" size={13} />
            </button>
          ) : (
            <button type="submit" className="send" aria-label="Send" title="Send" disabled={!canSend}>
              <Icon name="arrow-up" size={16} />
            </button>
          )}
        </div>
      </form>
    </div>
  );
}

/** Brine's machine: the container the chat runs in, with a shell. */
export function MachineView({ onError }: { onError: (m: string) => void }) {
  const { sessions } = useFeed();
  const readOnly = useReadOnly();
  const [id, setId] = useState<string | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  useEffect(() => {
    if (readOnly) return;
    chatApi
      .machine()
      .then((s) => setId(s.id))
      .catch((e: Error) => setFailed(e.message));
  }, [readOnly]);
  const session: Session | undefined = id
    ? sessions.get(id)
    : [...sessions.values()].find((s) => s.project === AGENT_PROJECT && s.cli === "shell");
  if (session)
    return (
      <Suspense fallback={<div className="flex-1 bg-[var(--term-bg)]" />}>
        <MachineShell session={session} onError={onError} />
      </Suspense>
    );
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-3 bg-[var(--term-bg)] p-6 text-center">
      <span className="brine-orb small">
        <BrineCube size={36} />
      </span>
      <p className="text-[13px] text-[var(--t2)]">
        {failed ?? (readOnly ? "Brine's machine is not running." : "Starting Brine's machine…")}
      </p>
    </div>
  );
}

/** Ask Brine on the right of any screen: the chat, its conversations and Brine's shell. */
export function BrineDock({ onError }: { onError: (m: string) => void }) {
  const d = useDock();
  const { data: ov } = useChatOverview();
  const [list, setList] = useState(false);
  const chat = useThread(d.tab === "chat" ? d.thread : null, onError);
  const ref = useRef<HTMLElement>(null);

  // A conversation that was deleted elsewhere: start a new one. Only one the
  // list has shown (or that it lacks the first time, left from an earlier
  // visit): a conversation just started here is not in the list until it
  // refreshes, and dropping it then lost the reply.
  const seen = useRef(new Set<string>());
  const checked = useRef(false);
  useEffect(() => {
    if (!ov) return;
    const first = !checked.current;
    checked.current = true;
    if (!d.thread) return;
    if (ov.threads.some((t) => t.id === d.thread)) seen.current.add(d.thread);
    else if (first || seen.current.has(d.thread)) dock.set({ thread: null });
  }, [ov, d.thread]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || !ref.current?.contains(e.target as Node)) return;
      if (list) setList(false);
      else dock.close();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [list]);

  const title = list ? "Conversations" : d.tab === "shell" ? "Brine's shell" : (chat.thread?.title ?? "Ask Brine");
  return (
    <aside ref={ref} className="brine-dock pt-safe" aria-label="Ask Brine">
      <header className="flex min-h-[52px] shrink-0 items-center gap-1.5 border-b border-[var(--line)] pr-2 pl-3.5">
        <span className={cn("brine-mark", chat.running && "busy")}>
          <BrineCube size={20} />
        </span>
        <h2 className="trunc ml-1.5 min-w-0 flex-1 text-[13.5px] font-semibold tracking-tight text-[var(--t1)]">
          {title}
        </h2>
        <div className="seg" role="group" aria-label="Chat or shell">
          <button
            type="button"
            aria-pressed={d.tab === "chat" && !list}
            title="Chat"
            aria-label="Chat"
            onClick={() => {
              setList(false);
              dock.set({ tab: "chat" });
            }}
          >
            <Icon name="chat" size={14} />
          </button>
          <button
            type="button"
            aria-pressed={d.tab === "shell" && !list}
            title="Brine's shell"
            aria-label="Shell"
            onClick={() => {
              setList(false);
              dock.set({ tab: "shell" });
            }}
          >
            <Icon name="term" size={14} />
          </button>
        </div>
        <button
          type="button"
          className="icon-btn"
          aria-label="Conversations"
          title="Conversations"
          aria-expanded={list}
          onClick={() => setList(!list)}
        >
          <Icon name="layers" size={15} />
        </button>
        <button
          type="button"
          className="icon-btn"
          aria-label="New chat"
          title="New chat"
          onClick={() => {
            setList(false);
            dock.set({ tab: "chat", thread: null });
          }}
        >
          <Icon name="plus" size={16} />
        </button>
        <button
          type="button"
          className="icon-btn hidden lg:inline-flex"
          aria-label="Open full page"
          title="Open full page"
          onClick={() =>
            navigate(
              d.tab === "shell" ? "/brine/shell" : d.thread ? `/brine/c/${encodeURIComponent(d.thread)}` : "/brine",
            )
          }
        >
          <Icon name="ext" size={14} />
        </button>
        <button type="button" className="icon-btn" aria-label="Close Ask Brine" title="Close" onClick={dock.close}>
          <Icon name="x" size={16} />
        </button>
      </header>
      <div key={list ? "list" : d.tab} className="view-in flex min-h-0 flex-1 flex-col">
        {list ? (
          <div className="scroll px-2 py-2">
            <ThreadList
              ov={ov}
              current={d.thread}
              onOpen={(id) => {
                setList(false);
                dock.set({ tab: "chat", thread: id });
              }}
              onDeleted={(id) => id === d.thread && dock.set({ thread: null })}
              onError={onError}
              bare
            />
          </div>
        ) : d.tab === "shell" ? (
          <MachineView onError={onError} />
        ) : (
          <ChatView
            key={d.thread ?? "new"}
            ov={ov}
            chat={chat}
            threadId={d.thread}
            onThread={(id) => dock.set({ thread: id })}
            onError={onError}
            narrow
          />
        )}
      </div>
    </aside>
  );
}

const PHASE_TEXT: Record<Phase, string> = {
  waiting: "Waiting for you",
  working: "Working",
  done: "Done",
  paused: "Paused",
  stopped: "Stopped",
};

/** The sessions this conversation started, read or typed into. */
function InThisConversation({ messages }: { messages: ChatMessage[] }) {
  const { sessions } = useFeed();
  const list = sessionsIn(
    messages,
    [...sessions.values()].filter(
      (s) => s.project !== AGENT_PROJECT && s.status !== "deleted" && s.status !== "trashed",
    ),
  );
  if (list.length === 0) return null;
  return (
    <section className="mb-2 border-b border-[var(--line)] px-2 pt-3 pb-3" aria-label="In this conversation">
      <p className="label px-2 pb-1.5">In this conversation</p>
      <ul className="space-y-0.5">
        {list.map((s, i) => {
          const ph = phaseOf(s);
          return (
            <li key={s.id} className="list-item-in" style={{ "--i": i } as CSSProperties}>
              <button
                type="button"
                className="flex w-full items-center gap-2 rounded-[10px] px-2 py-1.5 text-left hover:bg-[rgb(var(--ink)/0.05)]"
                onClick={() => navigate(`/s/${encodeURIComponent(s.name)}`)}
              >
                <span className="min-w-0 flex-1">
                  <span className="trunc block text-[13px] text-[var(--t1)]">{s.name}</span>
                  <span className="trunc block font-mono text-[10.5px] text-[var(--t4)]">{s.branch}</span>
                </span>
                <span
                  className={cn(
                    "chip",
                    ph === "waiting" ? "waiting" : ph === "working" ? "working" : ph === "done" ? "done" : "",
                  )}
                >
                  {ph === "working" ? <i className="dot" /> : null}
                  {PHASE_TEXT[ph]}
                </span>
              </button>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
