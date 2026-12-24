import { Component, useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { api, ApiError } from "../lib/api";
import { backoff } from "../lib/backoff";
import { useReadOnly } from "../lib/me";
import {
  buildPickPrompt,
  choosePort,
  FRAME_SANDBOX,
  PHONE_WIDTH,
  pickCommand,
  pickSummary,
  previewMessage,
  readFrameMessage,
  readPickMessage,
  rememberedPort,
  rememberedWidth,
  rememberPort,
  rememberWidth,
  stateOf,
  type PickCommand,
  type PickMessage,
  type PreviewInfo,
  type PreviewState,
  type PreviewWidth,
} from "../lib/preview";
import type { Session } from "../lib/sessions";
import { navigate } from "../lib/router";
import { useVicent } from "../lib/vicent";
import { OpenInVicent } from "./bridge";
import { Icon } from "./icons";

/** How long a page may take before the pane offers to reload it. */
const SLOW_MS = 20_000;
/** How often the port list is refreshed while the site shows. */
const REFRESH_MS = 10_000;
/** How long the selector in the page may take to answer "on". */
const PICK_READY_MS = 3_000;
/** How long "Sent to the session" stays. */
const SENT_MS = 3_000;
/** How long the page in the frame may take to say where it is. */
const PAGE_MS = 600;
/** How long "Waiting for the agent" may stay after a move is sent. */
const WAIT_MS = 180_000;

/** What was picked in the page, waiting for Send. */
type Pick = Extract<PickMessage, { kind: "select" | "move" }>;

/** The session's web server in a sandboxed frame, with what to do when it is not there. */
export function PreviewPane({ session, onError }: { session: Session; onError: (m: string) => void }) {
  const [info, setInfo] = useState<PreviewInfo | null>(null);
  const [port, setPort] = useState<number | undefined>(undefined);
  const [src, setSrc] = useState<string | null>(null);
  const [linkState, setLinkState] = useState<PreviewState | null>(null);
  const [frameState, setFrameState] = useState<PreviewState>("ok");
  const [loaded, setLoaded] = useState(false);
  const [slow, setSlow] = useState(false);
  const [width, setWidth] = useState<PreviewWidth>(rememberedWidth);
  /** Bumped for a new link: reload, an expired one, a retry. */
  const [linkTry, setLinkTry] = useState(0);
  /** Bumped to ask for the port list now. */
  const [poke, setPoke] = useState(0);
  /** New links asked for after "expired" in the current minute (at most 5). */
  const expiredTries = useRef({ n: 0, since: 0 });
  const readOnly = useReadOnly();
  const frame = useRef<HTMLIFrameElement>(null);
  /** Pages the frame has loaded: Select starts again in each. */
  const [loads, setLoads] = useState(0);
  /** Select mode, its selector's state in the page, and what was picked. */
  const [picking, setPicking] = useState(false);
  const [pickState, setPickState] = useState<"waiting" | "ready" | "failed">("waiting");
  const [pick, setPick] = useState<Pick | null>(null);
  /** Bumped for each pick, so the panel starts empty. */
  const [pickN, setPickN] = useState(0);
  const pickRef = useRef<Pick | null>(null);
  useEffect(() => {
    pickRef.current = pick;
  }, [pick]);
  const [sent, setSent] = useState(false);
  /** A move was sent and the page has not changed there yet. */
  const [waiting, setWaiting] = useState(false);

  // The port list, polled: quickly (with backoff) while there is nothing to
  // show, slowly while the site shows.
  useEffect(() => {
    let stop = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let attempt = 0;
    const load = () => {
      api
        .preview(session.id)
        .then((i) => {
          if (stop) return;
          setInfo(i);
          if (i.state === "ok") attempt = 0;
          const again = i.state === "ok" ? REFRESH_MS : previewMessage(i.state).retry ? backoff(attempt++) : 0;
          if (again) timer = setTimeout(load, again);
        })
        .catch((e: unknown) => {
          if (stop) return;
          if (e instanceof ApiError && e.status === 404) return; // the session is gone
          setInfo({ state: "lost", ports: [] });
          timer = setTimeout(load, backoff(attempt++));
        });
    };
    load();
    return () => {
      stop = true;
      clearTimeout(timer);
    };
  }, [session.id, session.status, poke]);

  // Which port: the one chosen before while it still listens. A port that
  // vanishes is kept (a dev server restarting) and shown as closed.
  useEffect(() => {
    if (info?.state !== "ok" || port !== undefined) return;
    setPort(choosePort(info.ports, rememberedPort(session.id)));
  }, [info, port, session.id]);

  // A fresh one-minute link for the frame.
  useEffect(() => {
    if (port === undefined) return;
    let stop = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    api
      .openPreview(session.id, port)
      .then(({ url }) => {
        if (stop) return;
        setSrc(url);
        setLinkState(null);
        setFrameState("ok");
        setLoaded(false);
        setSlow(false);
      })
      .catch((e: unknown) => {
        if (stop) return;
        const st = (e instanceof ApiError && stateOf(e.body)) || "lost";
        setLinkState(st);
        if (previewMessage(st).retry) timer = setTimeout(() => setLinkTry((n) => n + 1), backoff(Math.min(linkTry, 6)));
      });
    return () => {
      stop = true;
      clearTimeout(timer);
    };
  }, [session.id, port, linkTry]);

  // A page that takes too long gets a way out.
  useEffect(() => {
    if (!src || loaded) return;
    const t = setTimeout(() => setSlow(true), SLOW_MS);
    return () => clearTimeout(t);
  }, [src, loaded]);

  // States from Brine's own pages in the frame.
  useEffect(() => {
    const on = (e: MessageEvent) => {
      const m = readFrameMessage(e, src);
      if (!m) return;
      if (m.state === "expired") {
        const t = expiredTries.current;
        if (Date.now() - t.since > 60_000) Object.assign(t, { n: 0, since: Date.now() });
        if (t.n++ < 5) setTimeout(() => setLinkTry((n) => n + 1), backoff(t.n));
        else setTimeout(() => setLinkTry((n) => n + 1), Math.max(0, t.since + 60_000 - Date.now()));
        return;
      }
      // The site runs in the frame's origin and can post these too: only a
      // user action (reload, another port) resets the expired-link budget.
      setFrameState(m.state);
      if (m.state === "no-server" || m.state === "port-closed") setPoke((n) => n + 1);
    };
    window.addEventListener("message", on);
    return () => window.removeEventListener("message", on);
  }, [src]);

  /** A command to the selector in the frame, for the frame's origin only. */
  const tell = useCallback(
    (cmd: PickCommand) => {
      const w = frame.current?.contentWindow;
      if (!w || !src) return;
      try {
        w.postMessage(pickCommand(cmd), new URL(src).origin);
      } catch {
        /* the frame is going away */
      }
    },
    [src],
  );

  // Select mode: on in every page the frame loads (a link, a reload, the
  // dev server's own full reload), and a word when the page never answers.
  useEffect(() => {
    if (!picking || !loaded) return;
    setPickState("waiting");
    setWaiting(false); // a new page: whatever was sent shows as its code is now
    tell("on");
    const t = setTimeout(() => setPickState((s) => (s === "ready" ? s : "failed")), PICK_READY_MS);
    return () => clearTimeout(t);
  }, [picking, loaded, loads, tell]);

  // What the selector reports. The site can post the same messages: they
  // only fill the panel, and only Send (a click here) reaches the session.
  useEffect(() => {
    if (!picking) return;
    const on = (e: MessageEvent) => {
      const m = readPickMessage(e, src, frame.current?.contentWindow ?? null);
      if (!m) return;
      if (m.kind === "page") return; // "Open in Vicent" asked where the page is
      if (m.kind === "ready") setPickState("ready");
      else if (m.kind === "applied") setWaiting(false);
      else if (m.kind === "cancel") {
        if (pickRef.current?.kind === "move") tell("undo");
        setPick(null);
      } else {
        setPick(m);
        setPickN((n) => n + 1);
      }
    };
    window.addEventListener("message", on);
    return () => window.removeEventListener("message", on);
  }, [picking, src, tell]);

  useEffect(() => {
    if (!sent) return;
    const t = setTimeout(() => setSent(false), SENT_MS);
    return () => clearTimeout(t);
  }, [sent]);

  useEffect(() => {
    if (!waiting) return;
    const t = setTimeout(() => setWaiting(false), WAIT_MS);
    return () => clearTimeout(t);
  }, [waiting]);

  const togglePick = () => {
    if (picking) {
      tell("off");
      setPick(null);
      setWaiting(false);
    }
    setPicking(!picking);
  };
  const closePick = () => {
    if (pick?.kind === "move") tell("undo");
    else tell("clear");
    setPick(null);
  };
  const sendPick = async (note: string) => {
    if (!pick || port === undefined) return;
    await api.sendInput(session.id, buildPickPrompt(pick, note, port), true);
    setPick(null);
    if (pick.kind === "move") {
      // The page was never changed: it shows the old order until the agent's
      // edit reaches it, and the selector says when it does.
      tell("sent");
      setSent(false);
      setWaiting(true);
    } else {
      tell("clear");
      setSent(true);
    }
  };

  const choose = (p: number) => {
    expiredTries.current = { n: 0, since: 0 };
    rememberPort(session.id, p);
    setPort(p);
  };
  const reload = () => {
    expiredTries.current = { n: 0, since: 0 };
    setSrc(null);
    setLinkTry((n) => n + 1);
  };
  const openTab = useCallback(() => {
    if (port === undefined) return;
    // Opened now, while the click still counts, then sent to the link.
    const w = window.open("", "_blank");
    api
      .openPreview(session.id, port)
      .then(({ url }) => {
        if (w) {
          w.opener = null;
          w.location.href = url;
        } else window.open(url, "_blank", "noopener");
      })
      .catch((e: Error) => {
        w?.close();
        onError(e.message);
      });
  }, [port, session.id, onError]);
  // "Open in Vicent": the page the frame shows now is the first screen.
  const vs = useVicent();
  const [vicentOpen, setVicentOpen] = useState<string | null>(null);
  // Not installed and no release yet ("Coming soon"): the Vicent page has nothing to offer, so no button.
  const openInVicent = () => {
    if (port === undefined) return;
    if (vs && vs !== "off" && !vs.installed) {
      navigate("/vicent");
      return;
    }
    const w = frame.current?.contentWindow;
    let done = false;
    const finish = (page: string) => {
      if (done) return;
      done = true;
      window.removeEventListener("message", on);
      setVicentOpen(page);
    };
    const on = (e: MessageEvent) => {
      const m = readPickMessage(e, src, w ?? null);
      if (m?.kind === "page") finish(m.page);
    };
    window.addEventListener("message", on);
    if (w && src && loaded) tell("page");
    setTimeout(() => finish("/"), w && src && loaded ? PAGE_MS : 0);
  };
  const setW = (w: PreviewWidth) => {
    rememberWidth(w);
    setWidth(w);
  };

  const ports = info?.ports ?? [];
  const portGone = info?.state === "ok" && port !== undefined && !ports.some((p) => p.port === port);
  const shown: PreviewState | null =
    info && info.state !== "ok"
      ? info.state
      : portGone
        ? "port-closed"
        : (linkState ?? (frameState !== "ok" ? frameState : null));
  const canOpen = port !== undefined && info?.state === "ok";
  const frameUp = canOpen && !portGone;

  // A link opens once: when the frame goes away (port closed, session
  // paused) and comes back, it needs a fresh one, or it would show "expired".
  const relink = useRef(false);
  useEffect(() => {
    if (!frameUp) {
      if (src) {
        relink.current = true;
        setSrc(null);
      }
      return;
    }
    if (relink.current) {
      relink.current = false;
      setLinkTry((n) => n + 1);
    }
  }, [frameUp, src]);

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-[var(--term-bg)]" data-testid="preview">
      {/* One line at any width: in a narrow panel the button names give way to their icons. */}
      <div className="@container flex shrink-0 flex-nowrap items-center gap-2 border-b border-[var(--line)] px-2 py-1.5 [&>*]:shrink-0 [&>select]:min-w-0 [&>select]:shrink">
        {ports.length > 1 || (portGone && ports.length > 0) ? (
          <select
            className="field sm"
            aria-label="Port"
            value={port ?? ""}
            onChange={(e) => choose(Number(e.target.value))}
          >
            {portGone && port !== undefined ? <option value={port}>{`:${port} (closed)`}</option> : null}
            {ports.map((p) => (
              <option key={p.port} value={p.port}>
                {p.process ? `:${p.port} · ${p.process}` : `:${p.port}`}
              </option>
            ))}
          </select>
        ) : port !== undefined ? (
          <span
            className="font-mono text-[11.5px] text-[var(--t2)]"
            title="The port the site listens on in the session"
          >
            :{port}
            {ports[0]?.process ? <span className="text-[var(--t4)]"> · {ports[0].process}</span> : null}
          </span>
        ) : null}
        <span className="min-w-0 flex-1 !shrink" />
        {readOnly ? null : (
          <button
            type="button"
            className={"btn sm" + (picking ? " primary" : "")}
            aria-pressed={picking}
            title="Click an element to ask for a change, or drag one to move it"
            disabled={!picking && (!loaded || !frameUp || !!shown)}
            onClick={togglePick}
          >
            <Icon name="cursor" size={14} /> <span className="@max-[34rem]:sr-only">Select</span>
          </button>
        )}
        {readOnly || !vs || vs === "off" || (!vs.installed && vs.release === "none") ? null : (
          <button
            type="button"
            className="btn sm"
            title="Redesign these screens in Vicent, on a copy: the session's code changes only when you bring changes back"
            disabled={port === undefined || info?.state !== "ok"}
            onClick={openInVicent}
          >
            <Icon name="vicent" size={14} /> <span className="@max-[34rem]:sr-only">Open in Vicent</span>
          </button>
        )}
        <div className="seg" role="group" aria-label="Width">
          <button type="button" aria-pressed={width === "phone"} title="Phone width" onClick={() => setW("phone")}>
            <Icon name="phone" size={14} />
          </button>
          <button
            type="button"
            aria-pressed={width === "desktop"}
            title="Desktop width"
            onClick={() => setW("desktop")}
          >
            <Icon name="monitor" size={14} />
          </button>
        </div>
        <button
          type="button"
          className="icon-btn"
          aria-label="Reload"
          title="Reload"
          disabled={!canOpen}
          onClick={reload}
        >
          <Icon name="refresh" size={15} />
        </button>
        <button
          type="button"
          className="icon-btn"
          aria-label="Open in a new tab"
          title="Open in a new tab"
          disabled={!canOpen}
          onClick={openTab}
        >
          <Icon name="ext" size={15} />
        </button>
      </div>
      <div className="relative flex min-h-0 flex-1 justify-center overflow-auto">
        {src && frameUp ? (
          <iframe
            ref={frame}
            key={src}
            src={src}
            title={`Preview of ${session.name}`}
            sandbox={FRAME_SANDBOX}
            referrerPolicy="no-referrer"
            allow="clipboard-write"
            onLoad={() => {
              setLoaded(true);
              setLoads((n) => n + 1);
            }}
            className="h-full border-0 bg-white"
            style={width === "phone" ? { width: PHONE_WIDTH, maxWidth: "100%" } : { width: "100%" }}
          />
        ) : null}
        {shown ? (
          <Notice
            state={shown}
            port={port}
            onOpenTab={shown === "frame-refused" ? openTab : undefined}
            onReload={previewMessage(shown).retry ? undefined : canOpen ? reload : undefined}
          />
        ) : !src || !canOpen ? (
          <Notice state={null} text="Looking for the session's web server…" />
        ) : !loaded ? (
          <Notice
            state={null}
            text={slow ? "The site is taking long to load." : "Loading the preview…"}
            onReload={slow ? reload : undefined}
            faint={!slow}
          />
        ) : null}
        {picking && !shown && loaded ? (
          pick ? (
            <PickPanel key={pickN} pick={pick} onSend={sendPick} onClose={closePick} onError={onError} />
          ) : waiting ? (
            <p role="status" className="pick-note">
              <span className="live-dot" aria-hidden /> Sent. Waiting for the agent to move it…
            </p>
          ) : sent ? (
            <p role="status" className="pick-note">
              <Icon name="check" size={14} /> Sent to the session
            </p>
          ) : pickState === "failed" ? (
            <p role="status" className="pick-note">
              The selector could not start on this page. Reload it, or the site's security settings may block it.
            </p>
          ) : null
        ) : null}
      </div>
      {vicentOpen !== null && port !== undefined ? (
        <OpenInVicent
          session={session.id}
          sessionName={session.name}
          port={port}
          path={vicentOpen}
          onClose={() => setVicentOpen(null)}
        />
      ) : null}
    </div>
  );
}

/** What was picked, and what the person wants done with it. */
function PickPanel({
  pick,
  onSend,
  onClose,
  onError,
}: {
  pick: Pick;
  onSend: (note: string) => Promise<void>;
  onClose: () => void;
  onError: (m: string) => void;
}) {
  const [note, setNote] = useState("");
  const [sending, setSending] = useState(false);
  const move = pick.kind === "move";
  const ready = !sending && (move || note.trim() !== "");
  const send = () => {
    if (!ready) return;
    setSending(true);
    onSend(note)
      .catch((e: Error) => onError(e.message))
      .finally(() => setSending(false));
  };
  const what = pickSummary(pick.el);
  const to = move ? pickSummary(pick.target) : "";
  return (
    <form
      className="pick-panel"
      aria-label="Selected element"
      onSubmit={(e) => {
        e.preventDefault();
        send();
      }}
    >
      <p className="truncate font-mono text-[12px] text-[var(--t2)]" title={move ? undefined : what}>
        {!move
          ? what
          : pick.where === "before"
            ? `Move ${what} before ${to}`
            : pick.where === "after"
              ? `Move ${what} after ${to}`
              : `Move ${what} into ${to}`}
      </p>
      <textarea
        className="field w-full"
        rows={2}
        maxLength={4000}
        autoFocus
        aria-label={move ? "Notes (optional)" : "What should change?"}
        placeholder={move ? "Notes (optional)" : "What should change?"}
        value={note}
        onChange={(e) => setNote(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
            e.preventDefault();
            send();
          } else if (e.key === "Escape") {
            e.preventDefault();
            onClose();
          }
        }}
      />
      <div className="flex justify-end gap-2">
        <button type="button" className="btn" onClick={onClose} disabled={sending}>
          {move ? "Undo" : "Cancel"}
        </button>
        <button type="submit" className="btn primary" disabled={!ready}>
          Send
        </button>
      </div>
    </form>
  );
}

/** A message over the frame: what happened and what to do. */
function Notice({
  state,
  text,
  port,
  onOpenTab,
  onReload,
  faint,
}: {
  state: PreviewState | null;
  text?: string;
  port?: number;
  onOpenTab?: () => void;
  onReload?: () => void;
  faint?: boolean;
}) {
  const m = state ? previewMessage(state, port) : null;
  return (
    <div
      role="status"
      data-state={state ?? "loading"}
      className={
        "absolute inset-0 flex flex-col items-center justify-center gap-3 p-6 text-center " +
        (faint ? "pointer-events-none bg-transparent" : "bg-[var(--term-bg)]")
      }
    >
      <p className="max-w-md text-[13px] text-[var(--t2)]">{m ? m.text : text}</p>
      {m?.retry ? <span className="live-dot" aria-hidden /> : null}
      <div className="flex gap-2">
        {onOpenTab ? (
          <button type="button" className="btn primary sm" onClick={onOpenTab}>
            <Icon name="ext" size={14} /> Open in a new tab
          </button>
        ) : null}
        {onReload ? (
          <button type="button" className="btn sm" onClick={onReload}>
            <Icon name="refresh" size={14} /> Reload
          </button>
        ) : null}
      </div>
    </div>
  );
}

/** Keeps a failure in the preview from taking the session page (and its terminal) down. */
export class PreviewBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  override state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  override render() {
    if (!this.state.failed) return this.props.children;
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 bg-[var(--term-bg)] p-6 text-center">
        <p className="text-[13px] text-[var(--t2)]">The preview stopped working. The terminal is not affected.</p>
        <button type="button" className="btn sm" onClick={() => this.setState({ failed: false })}>
          <Icon name="refresh" size={14} /> Try again
        </button>
      </div>
    );
  }
}
