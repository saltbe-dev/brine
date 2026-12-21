// The bridge between a session and Vicent (lib/bridge.ts): "Open in Vicent"
// from a preview, the review of Vicent's changes, and what the Vicent tab
// says about a copy it shows.
import { useCallback, useEffect, useRef, useState } from "react";
import { cn } from "../brand";
import { api } from "../lib/api";
import {
  bridge,
  bridgeProblem,
  OPEN_STEPS,
  projectOfPath,
  REVIEW_STEPS,
  startText,
  stepLabel,
  stepStates,
  useReviews,
  useShownReview,
  type BridgeInfo,
  type BridgeOpen,
  type BridgeProblem,
  type BridgeResult,
  type BridgeReview,
  type SettingsFile,
  limitText,
} from "../lib/bridge";
import { useFeedEvent } from "../lib/feed";
import { navigate, usePath } from "../lib/router";
import { routeFor, vicent } from "../lib/vicent";
import { Icon } from "./icons";
import { Sheet } from "./sheet";
import { DiffFileView } from "./task-parts";

/** Projects opened in this tab whose session's server was not running. */
const noServer = new Set<string>();

/** The steps of an open or a review, as a list: done, now, to come. */
function Steps({ steps, now }: { steps: readonly string[]; now: string | null }) {
  const states = stepStates(steps, now);
  return (
    <ol className="grid gap-2" aria-live="polite">
      {steps.map((s, i) => (
        <li
          key={s}
          className={cn(
            "flex items-center gap-2.5 text-[13px]",
            states[i] === "todo" ? "text-[var(--t4)]" : "text-[var(--t1)]",
          )}
        >
          {states[i] === "done" ? (
            <Icon name="check" size={14} className="c-green shrink-0" />
          ) : states[i] === "now" ? (
            <span className="live-dot shrink-0" aria-hidden />
          ) : (
            <span className="inline-block h-[14px] w-[14px] shrink-0" aria-hidden />
          )}
          {stepLabel(s)}
        </li>
      ))}
    </ol>
  );
}

/** The step a "vicent.bridge" event names, for a session and an operation. */
function useStep(op: string, session: string | null): [string | null, (s: string | null) => void] {
  const [step, setStep] = useState<string | null>(null);
  const on = useCallback(
    (d: unknown) => {
      const e = d as { session?: unknown; op?: unknown; step?: unknown } | null;
      if (!e || e.op !== op || typeof e.step !== "string" || e.step === "done" || e.step === "failed") return;
      if (session && e.session !== session) return;
      setStep(e.step);
    },
    [op, session],
  );
  useFeedEvent("vicent.bridge", on);
  return [step, setStep];
}

// ---------- Open in Vicent

type OpenPhase = { kind: "working" } | { kind: "problem"; p: BridgeProblem };

/** The dialog of "Open in Vicent": its steps, and the questions on the way. */
export function OpenInVicent({
  session,
  sessionName,
  port,
  path,
  onClose,
}: {
  session: string;
  sessionName: string;
  port: number;
  path: string;
  onClose: () => void;
}) {
  const [phase, setPhase] = useState<OpenPhase>({ kind: "working" });
  const [step, setStep] = useStep("open", session);
  const live = useRef(true);
  useEffect(() => {
    live.current = true; // again after a remount
    return () => {
      live.current = false;
    };
  }, []);

  const run = useCallback(
    (more: Partial<BridgeOpen>) => {
      setPhase({ kind: "working" });
      setStep(null);
      api
        .bridgeOpen({ session, port, paths: [path], ...more })
        .then((o) => {
          if (!o.server) noServer.add(o.project);
          if (!live.current) return;
          onClose();
          navigate(routeFor(o.path));
        })
        .catch((e: unknown) => {
          if (!live.current) return;
          const p = bridgeProblem(e);
          if (p.code === "absent") {
            onClose();
            navigate("/vicent");
            return;
          }
          setPhase({ kind: "problem", p });
        });
    },
    [session, port, path, onClose, setStep],
  );
  const answers = useRef<Partial<BridgeOpen>>({});
  const again = (more: Partial<BridgeOpen>) => {
    answers.current = { ...answers.current, ...more };
    run(answers.current);
  };
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    run({});
  }, [run]);

  let body;
  if (phase.kind === "working") {
    body = (
      <>
        <p className="sub mb-4">
          Vicent opens a copy of {sessionName}'s site. The session's own code does not change until you bring changes
          back.
        </p>
        <Steps steps={OPEN_STEPS} now={step} />
      </>
    );
  } else {
    const p = phase.p;
    switch (p.code) {
      case "unsent":
        body = (
          <>
            <p className="mb-3 text-[13px]">
              Vicent has changes not sent to this session. Opening the session's code again would replace them.
            </p>
            {p.files.length ? <FileList files={p.files} /> : null}
            <div className="mt-4 flex flex-wrap gap-2">
              <button
                type="button"
                className="btn primary"
                onClick={() => {
                  onClose();
                  navigate(routeFor(p.path || "/"));
                }}
              >
                <Icon name="vicent" size={14} /> Open Vicent
              </button>
              <button type="button" className="btn danger" onClick={() => again({ replace: true })}>
                Replace with the session's code
              </button>
            </div>
          </>
        );
        break;
      case "settings":
        body = <SettingsQuestion files={p.files} onAnswer={(yes) => again({ settings: yes ? "yes" : "no" })} />;
        break;
      case "session-off":
        body = (
          <>
            <p className="mb-4 text-[13px]">
              The session is {p.state}. It needs to run so Vicent can copy its code and reach its server.
            </p>
            <button type="button" className="btn primary" onClick={() => again({ start: true })}>
              <Icon name="play" size={14} /> Resume the session and open
            </button>
          </>
        );
        break;
      case "old":
        body = (
          <>
            <p className="mb-4 text-[13px]">Update Vicent to use this.</p>
            <button
              type="button"
              className="btn primary"
              onClick={() => {
                void vicent.install().catch(() => {});
                onClose();
                navigate("/settings/storage");
              }}
            >
              <Icon name="refresh" size={14} /> Update
            </button>
          </>
        );
        break;
      case "start":
        body = <ProblemText text={startText(p.state)} onRetry={() => run(answers.current)} />;
        break;
      case "conflict":
        body = <ProblemText text="Something changed meanwhile. Try again." onRetry={() => run(answers.current)} />;
        break;
      default:
        body = <ProblemText text={p.message} onRetry={() => run(answers.current)} />;
    }
  }
  return (
    <Sheet title="Open in Vicent" onClose={onClose}>
      {body}
    </Sheet>
  );
}

function ProblemText({ text, onRetry }: { text: string; onRetry: () => void }) {
  return (
    <>
      <p role="alert" className="mb-4 text-[13px]">
        {text}
      </p>
      <button type="button" className="btn" onClick={onRetry}>
        <Icon name="refresh" size={14} /> Try again
      </button>
    </>
  );
}

function FileList({ files }: { files: string[] }) {
  return (
    <ul className="mono max-h-40 overflow-y-auto rounded-[var(--r-md)] border border-[var(--line)] px-3 py-2 text-[12px]">
      {files.map((f) => (
        <li key={f} className="trunc" title={f}>
          {f}
        </li>
      ))}
    </ul>
  );
}

/** The app's .env settings: names of files and variables, never values. */
function SettingsQuestion({
  files,
  onAnswer,
  opened,
}: {
  files: SettingsFile[];
  onAnswer: (yes: boolean) => void;
  /** Asked again about a copy already open: "Not now" rather than "Open without them". */
  opened?: boolean;
}) {
  return (
    <>
      <p className="mb-2 text-[13px]">
        Use this app's settings in Vicent? They are given to its server while it is open, and are not saved there.
      </p>
      <p className="sub mb-3">Without them the screens still open; some may show sample data.</p>
      <ul className="mb-4 grid max-h-48 gap-2 overflow-y-auto">
        {files.map((f) => (
          <li key={f.name} className="text-[12px]">
            <span className="mono font-medium">{f.name}</span>
            {f.vars.length ? (
              <span className="mono block break-words text-[var(--t3)]">{f.vars.join(", ")}</span>
            ) : null}
          </li>
        ))}
      </ul>
      <div className="flex flex-wrap gap-2">
        <button type="button" className="btn primary" onClick={() => onAnswer(true)}>
          Use them
        </button>
        <button type="button" className="btn" onClick={() => onAnswer(false)}>
          {opened ? "Not now" : "Open without them"}
        </button>
      </div>
    </>
  );
}

/** The settings question again, for a copy already open (Vicent asked). */
export function SettingsSheet({ project, onClose }: { project: string; onClose: () => void }) {
  const [files, setFiles] = useState<SettingsFile[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api.bridgeSettingsFiles(project).then(
      (r) => setFiles(r.files),
      (e: Error) => setError(e.message),
    );
  }, [project]);
  const answer = (yes: boolean) =>
    void api.bridgeSettings(project, yes).then(onClose, (e: Error) => setError(e.message));
  return (
    <Sheet title="The app's settings" onClose={onClose}>
      {error ? (
        <p role="alert" className="text-[13px]">
          {error}
        </p>
      ) : files ? (
        <SettingsQuestion files={files} onAnswer={answer} opened />
      ) : (
        <div className="h-24 animate-pulse" aria-busy="true" />
      )}
    </Sheet>
  );
}

// ---------- the review

type ReviewPhase =
  | { kind: "loading" }
  | { kind: "review"; rv: BridgeReview; busy: boolean; note?: string }
  | { kind: "accepted"; rv: BridgeReview; res: BridgeResult; undone: boolean; busy: boolean }
  | { kind: "agent"; rv: BridgeReview }
  | { kind: "nothing" }
  | { kind: "off"; state: string; resume: () => void }
  | { kind: "error"; message: string };

/** The review sheet, wherever it is asked for. */
export function ReviewHost({ onError }: { onError: (m: string) => void }) {
  const shown = useShownReview();
  const pathname = usePath();
  const reviews = useReviews();
  // On a copy's page in Vicent, a review waiting for it shows by itself, once.
  const seen = useRef(new Set<string>());
  const here = projectOfPath(pathname);
  useEffect(() => {
    if (!here || seen.current.has(here) || !reviews.some((r) => r.project === here)) return;
    seen.current.add(here);
    bridge.show(here, false);
  }, [here, reviews]);
  if (!shown) return <ReviewBanner />;
  return (
    <ReviewSheet
      key={shown.project + String(shown.fetch)}
      project={shown.project}
      fetch={shown.fetch}
      onError={onError}
    />
  );
}

/** A review the agent proposed, from any page. */
function ReviewBanner() {
  const reviews = useReviews();
  const pathname = usePath();
  const [hidden, setHidden] = useState<string[]>([]);
  const r = reviews.find((x) => !hidden.includes(x.project) && projectOfPath(pathname) !== x.project);
  if (!r) return null;
  return (
    <div className="pt-safe pointer-events-none fixed inset-x-0 top-0 z-[70] flex justify-center px-4">
      <div className="pop pop-in pointer-events-auto mt-3 flex max-w-md items-center gap-3 px-3 py-2.5">
        <Icon name="vicent" size={16} className="shrink-0" />
        <button
          type="button"
          className="min-w-0 flex-1 text-left"
          onClick={() => {
            navigate(`/vicent/p/${encodeURIComponent(r.project)}`);
            bridge.show(r.project, false);
          }}
        >
          <span className="block text-[13px] font-medium">Review changes from Vicent</span>
          <span className="sub trunc block">
            {r.files === 1 ? `${r.session_name} · 1 file` : `${r.session_name} · ${r.files} files`}
          </span>
        </button>
        <button
          type="button"
          className="icon-btn"
          aria-label="Not now"
          onClick={() => setHidden((h) => [...h, r.project])}
        >
          <Icon name="x" size={14} />
        </button>
      </div>
    </div>
  );
}

function ReviewSheet({ project, fetch, onError }: { project: string; fetch: boolean; onError: (m: string) => void }) {
  const [phase, setPhase] = useState<ReviewPhase>({ kind: "loading" });
  const [step] = useStep("review", null);
  const [open, setOpen] = useState<string | null>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true; // again after a remount
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(
    (ask: boolean, start = false) => {
      setPhase({ kind: "loading" });
      const got = (rv: BridgeReview) => live.current && setPhase({ kind: "review", rv, busy: false });
      const fail = (e: unknown) => {
        if (!live.current) return;
        const p = bridgeProblem(e);
        if (p.code === "nothing") setPhase({ kind: "nothing" });
        else if (p.code === "session-off") setPhase({ kind: "off", state: p.state, resume: () => load(true, true) });
        else if (p.code === "start") setPhase({ kind: "error", message: startText(p.state) });
        else if (p.code === "old") setPhase({ kind: "error", message: "Update Vicent to use this." });
        else setPhase({ kind: "error", message: "message" in p ? p.message : "Something went wrong." });
      };
      if (ask) api.bridgeReview(project, start).then(got, fail);
      else
        api
          .bridgeInfo(project)
          .then((i) => (i.review ? got(i.review) : api.bridgeReview(project).then(got)))
          .catch(fail);
    },
    [project],
  );
  useEffect(() => load(fetch), [load, fetch]);

  // Nothing brought into the session: Vicent hears the review closed.
  const brought = useRef(false);
  const close = () => {
    if (!brought.current) bridge.closedWithout(project);
    bridge.close();
  };
  const notNow = () => {
    void api.bridgeDismiss(project).catch(() => {});
    close();
  };
  const accept = (rv: BridgeReview, start = false) => {
    setPhase({ kind: "review", rv, busy: true });
    api
      .bridgeAccept(project, rv.head, start)
      .then((res) => {
        brought.current = true;
        bridge.returned(project);
        if (live.current) setPhase({ kind: "accepted", rv, res, undone: false, busy: false });
      })
      .catch((e: unknown) => {
        if (!live.current) return;
        const p = bridgeProblem(e);
        if (p.code === "session-off") setPhase({ kind: "off", state: p.state, resume: () => accept(rv, true) });
        else if (p.code === "conflict") setPhase({ kind: "review", rv: { ...rv, conflicts: p.files }, busy: false });
        else if (p.code === "working") setPhase({ kind: "review", rv: { ...rv, working: true }, busy: false });
        else if (p.code === "changed") load(true);
        else setPhase({ kind: "review", rv, busy: false, note: "message" in p ? p.message : undefined });
      });
  };
  const toAgent = (rv: BridgeReview) => {
    setPhase({ kind: "review", rv, busy: true });
    api
      .bridgeAgent(project)
      .then(() => live.current && setPhase({ kind: "agent", rv }))
      .catch((e: unknown) => {
        if (!live.current) return;
        const p = bridgeProblem(e);
        setPhase({ kind: "review", rv, busy: false, note: "message" in p ? p.message : undefined });
      });
  };
  const undo = (rv: BridgeReview, res: BridgeResult, start = false) => {
    setPhase({ kind: "accepted", rv, res, undone: false, busy: true });
    api
      .bridgeUndo(project, start)
      .then(() => live.current && setPhase({ kind: "accepted", rv, res, undone: true, busy: false }))
      .catch((e: unknown) => {
        if (!live.current) return;
        const p = bridgeProblem(e);
        if (p.code === "session-off") {
          setPhase({ kind: "off", state: p.state, resume: () => undo(rv, res, true) });
          return;
        }
        onError("message" in p ? p.message : "Something went wrong.");
        setPhase({ kind: "accepted", rv, res, undone: false, busy: false });
      });
  };
  const toPreview = (name: string) => {
    close();
    navigate(`/s/${encodeURIComponent(name)}#preview`);
  };

  let body;
  switch (phase.kind) {
    case "loading":
      body = (
        <>
          <p className="sub mb-4">Nothing enters the session's code before you accept.</p>
          <Steps steps={REVIEW_STEPS} now={step} />
        </>
      );
      break;
    case "nothing":
      body = (
        <>
          <p className="mb-4 text-[13px]">
            Nothing new to bring back: the session already has every change made in Vicent.
          </p>
          <button type="button" className="btn" onClick={close}>
            Close
          </button>
        </>
      );
      break;
    case "error":
      body = <ProblemText text={phase.message} onRetry={() => load(true)} />;
      break;
    case "off":
      body = (
        <>
          <p className="mb-4 text-[13px]">
            The session is {phase.state}. It needs to run to compare and bring in Vicent's changes.
          </p>
          <div className="flex flex-wrap gap-2">
            <button type="button" className="btn primary" onClick={phase.resume}>
              <Icon name="play" size={14} /> Resume the session
            </button>
            <button type="button" className="btn" onClick={close}>
              Not now
            </button>
          </div>
        </>
      );
      break;
    case "agent":
      body = (
        <>
          <p className="mb-4 text-[13px]">
            The changes went to the agent of {phase.rv.session_name}, with the files that conflict. It merges them in
            the session; look at its terminal for how it goes.
          </p>
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              className="btn primary"
              onClick={() => {
                close();
                navigate(`/s/${encodeURIComponent(phase.rv.session_name)}`);
              }}
            >
              <Icon name="term" size={14} /> Open the session
            </button>
            <button type="button" className="btn" onClick={close}>
              Close
            </button>
          </div>
        </>
      );
      break;
    case "accepted": {
      const { rv, res } = phase;
      body = (
        <>
          <p role="status" className="mb-4 flex items-start gap-2 text-[13px]">
            <Icon name="check" size={15} className="c-green mt-0.5 shrink-0" />
            {phase.undone
              ? `Undone: ${res.session} is back to how it was, with its later work kept.`
              : res.uncommitted
                ? res.files === 1
                  ? `Brought into ${res.session}, uncommitted: 1 file changed in the work tree.`
                  : `Brought into ${res.session}, uncommitted: ${res.files} files changed in the work tree.`
                : res.files === 1
                  ? `Brought into ${res.session}: one commit with 1 file.`
                  : `Brought into ${res.session}: one commit with ${res.files} files.`}
          </p>
          <div className="flex flex-wrap gap-2">
            <button type="button" className="btn primary" onClick={() => toPreview(rv.session_name)}>
              <Icon name="monitor" size={14} /> Open the session's preview
            </button>
            {!phase.undone && res.can_undo ? (
              <button type="button" className="btn" disabled={phase.busy} onClick={() => undo(rv, res)}>
                <Icon name="restore" size={14} /> {phase.busy ? "Undoing…" : "Undo"}
              </button>
            ) : null}
            <button type="button" className="btn" onClick={close}>
              Close
            </button>
          </div>
        </>
      );
      break;
    }
    case "review": {
      const { rv, busy } = phase;
      const conflicts = rv.conflicts.length > 0;
      body = (
        <>
          <p className="sub mb-3">
            {rv.diff.total === 1
              ? `For ${rv.session_name} · 1 file. Nothing enters the session's code before you accept.`
              : `For ${rv.session_name} · ${rv.diff.total} files. Nothing enters the session's code before you accept.`}
          </p>
          {rv.working ? (
            <p role="status" className="mb-3 flex items-start gap-2 text-[13px]">
              <Icon name="clock" size={14} className="mt-0.5 shrink-0" />
              The session's agent is working. Bring the changes in when it finishes.
            </p>
          ) : null}
          {conflicts ? (
            <div className="mb-3 rounded-[var(--r-md)] border border-[rgb(248_113_113/0.4)] p-3">
              <p className="mb-2 text-[13px]">
                These files changed in the session too, so nothing can be brought in by itself. The session's agent can
                merge them.
              </p>
              <FileList files={rv.conflicts} />
              <button type="button" className="btn mt-3" disabled={busy || rv.working} onClick={() => toAgent(rv)}>
                <Icon name="spark" size={14} /> Ask the agent to merge
              </button>
            </div>
          ) : null}
          {rv.uncommitted && !conflicts ? (
            <p role="status" className="mb-3 flex items-start gap-2 text-[13px]">
              <Icon name="info" size={14} className="mt-0.5 shrink-0" />
              Vicent changed lines the session is still editing, uncommitted, so the two cannot be told apart. The
              changes will go into the work tree without a commit.
            </p>
          ) : null}
          {phase.note ? (
            <p role="alert" className="mb-3 text-[13px]">
              {phase.note}
            </p>
          ) : null}
          <ul className="diff-list mb-4">
            {rv.diff.files.map((f) => (
              <DiffFileView
                key={f.path}
                f={f}
                open={open === f.path}
                onToggle={() => setOpen((o) => (o === f.path ? null : f.path))}
              />
            ))}
          </ul>
          {rv.diff.truncated ? <p className="sub mb-3">Only the first files are listed.</p> : null}
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              className="btn primary flex-1"
              disabled={busy || conflicts || rv.working}
              onClick={() => accept(rv)}
            >
              <Icon name="check" size={14} /> {busy ? "Working…" : "Bring into session"}
            </button>
            <button type="button" className="btn flex-1" disabled={busy} onClick={notNow}>
              Not now
            </button>
          </div>
        </>
      );
    }
  }
  return (
    <Sheet title="Review changes from Vicent" onClose={close} wide>
      {body}
    </Sheet>
  );
}

// ---------- in the Vicent tab

/** A bar above a copy from a session: where it came from, its settings, its server. */
export function ProjectBar({ onError }: { onError: (m: string) => void }) {
  const project = projectOfPath(usePath());
  const [info, setInfo] = useState<BridgeInfo | null>(null);
  const [asked, setAsked] = useState(false);
  useEffect(() => {
    setInfo(null);
    setAsked(false);
    if (!project) return;
    let live = true;
    let next: ReturnType<typeof setTimeout> | undefined;
    // Every 3 s while the tunnel is still coming up (after Open or Bring
    // back), else every 30 s: Vicent's run may reach a usage limit, or come
    // back from one.
    const read = () =>
      api
        .bridgeInfo(project)
        .then(
          (i) => {
            if (!live) return;
            setInfo(i);
            next = setTimeout(() => void read(), i.tunnel.up ? 30_000 : 3_000);
          },
          () => {
            if (live) next = setTimeout(() => void read(), 30_000);
          },
        );
    void read();
    return () => {
      live = false;
      clearTimeout(next);
    };
  }, [project]);
  if (!project || !info) return null;
  const stopSettings = () =>
    void api
      .bridgeSettings(project, false)
      .then(() => setInfo({ ...info, settings: "no" }))
      .catch((e: Error) => onError(e.message));
  const startServer = () =>
    void api
      .bridgeStartServer(project)
      .then(() => setAsked(true))
      .catch((e: Error) => onError(e.message));
  const serverOff = (info.server === false || noServer.has(project)) && !info.tunnel.up;
  const from = info.session_name ?? "a session";
  const limit = limitText(info.run);
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 text-[12px] text-[var(--t2)] lg:px-0">
      <span className="flex items-center gap-1.5">
        <Icon name="branch" size={13} />
        <span>{`From ${from}`}</span>
      </span>
      {info.tunnel.up ? <span>Connected to the session's server</span> : null}
      {limit ? (
        <span className="flex items-center gap-1.5 text-[var(--danger)]" role="status">
          <Icon name="warn" size={13} />
          {limit}
        </span>
      ) : null}
      {info.settings === "yes" ? (
        <span className="flex items-center gap-2">
          Uses the app's settings
          <button type="button" className="btn sm" onClick={stopSettings}>
            Stop using the app's settings
          </button>
        </span>
      ) : null}
      {serverOff ? (
        asked ? (
          <span>Asked the session's agent to start its server.</span>
        ) : (
          <span className="flex items-center gap-2">
            The session's server is not running
            <button type="button" className="btn sm" onClick={startServer}>
              Start the session's server
            </button>
          </span>
        )
      ) : null}
    </div>
  );
}
