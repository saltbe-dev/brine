import { FitAddon } from "@xterm/addon-fit";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { Terminal } from "@xterm/xterm";
import { useEffect, useRef, useState } from "react";
import { imageNotReady, wsURL } from "../lib/api";
import { signInLink } from "../lib/sign-in-link";
import { CopyLabel, copyTitle } from "./copy";
import { Icon } from "./icons";
import { useCopy } from "../lib/use-copy";
import { terminalTheme } from "./term-theme";

// Colours in the text Brine writes into the terminal.
const ANSI = new RegExp(`${String.fromCharCode(27)}\\[[0-9;]*m`, "g");

type State = "starting" | "live" | "ended" | "failed";

/**
 * A throwaway terminal running an account's official sign-in command
 * (`claude setup-token`, `codex login --device-auth`, `gh auth login`) in its
 * own container. Nothing is kept: no history, no reconnect, and closing it
 * removes the container. Links open in a new tab.
 */
export default function SignInTerminal({
  account,
  onEnd,
  codeField,
}: {
  /** An account's id, or one more GitHub sign-in ("github-1a2b3c4d"). */
  account: string;
  onEnd: () => void;
  /** Shows a field for the code the sign-in page gives back; it is typed into the terminal with Enter. */
  codeField?: string;
}) {
  const host = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<State>("starting");
  const [code, setCode] = useState("");
  // Guided (codeField): the sign-in link as a button and the code field; the
  // terminal itself stays folded away for when something goes wrong.
  const guided = !!codeField;
  const [link, setLink] = useState<string | null>(null);
  const [sent, setSent] = useState(false);
  const [stuck, setStuck] = useState(false);
  const [failedText, setFailedText] = useState("");
  useEffect(() => {
    if (!sent) return;
    const t = setTimeout(() => setStuck(true), 20_000);
    return () => clearTimeout(t);
  }, [sent]);
  const io = useRef<{ send: (s: string) => void; copy: () => string }>({ send: () => {}, copy: () => "" });
  const endRef = useRef(onEnd);
  useEffect(() => {
    endRef.current = onEnd;
  });
  const [copyState, copy] = useCopy();
  // Nothing on screen yet: the container may still be starting.
  const [quiet, setQuiet] = useState(true);
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    if (!quiet) return;
    const t = setTimeout(() => setSlow(true), 12_000);
    return () => clearTimeout(t);
  }, [quiet]);

  useEffect(() => {
    const el = host.current;
    if (!el) return;
    const term = new Terminal({
      allowProposedApi: true,
      cursorBlink: true,
      fontFamily: '"JetBrains Mono Variable", ui-monospace, Menlo, monospace',
      fontSize: window.innerWidth < 500 ? 11 : 12.5,
      lineHeight: 1.15,
      scrollback: 500,
      theme: terminalTheme(),
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new Unicode11Addon());
    term.loadAddon(
      new WebLinksAddon((_e, uri) => {
        window.open(uri, "_blank", "noopener,noreferrer");
      }),
    );
    term.unicode.activeVersion = "11";
    term.options.linkHandler = {
      activate: (_e, uri) => {
        window.open(uri, "_blank", "noopener,noreferrer");
      },
    };
    term.open(el);
    try {
      fit.fit();
    } catch {
      /* hidden */
    }
    const enc = new TextEncoder();
    const dec = new TextDecoder();
    let tail = "";
    const sock = new WebSocket(
      wsURL(`/api/v1/accounts/${account}/sign-in?cols=${Math.max(term.cols, 60)}&rows=${term.rows}`),
    );
    sock.binaryType = "arraybuffer";
    let ended = false;
    let output = false;
    let startFailed = false;
    let plain = "";
    const send = (d: string) => {
      if (sock.readyState === WebSocket.OPEN) sock.send(enc.encode(d));
    };
    sock.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => {
      if (typeof ev.data === "string") {
        const m = JSON.parse(ev.data) as { t: string; start_failed?: boolean; reason?: string; image?: string };
        if (m.t === "ready") setState("live");
        if (m.t === "exit") {
          ended = true;
          // Brine could not start the sign-in and said why in the terminal:
          // keep it on screen instead of closing it.
          if (m.start_failed) {
            startFailed = true;
            setFailedText(m.reason === "image_missing" ? imageNotReady(m.image) : plain.replace(ANSI, "").trim());
          }
        }
        return;
      }
      output = true;
      setQuiet(false);
      term.write(new Uint8Array(ev.data));
      const chunk = dec.decode(ev.data, { stream: true });
      plain = (plain + chunk).slice(-4096);
      if (guided) {
        tail = (tail + chunk).slice(-16_384);
        const url = signInLink(tail);
        if (url) setLink(url);
      }
    };
    sock.onerror = () => setState("failed");
    sock.onclose = () => {
      setState((s) => (s === "starting" && !ended ? "failed" : "ended"));
      // A sign-in that closed without a word stays on screen with its
      // explanation (and a way back); ending it here would hide it.
      if (output && !startFailed) endRef.current();
    };
    term.onData(send);
    term.onResize(({ cols, rows }) => {
      if (sock.readyState === WebSocket.OPEN) sock.send(JSON.stringify({ t: "resize", cols, rows }));
    });
    const ro = new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        /* hidden */
      }
    });
    ro.observe(el);
    io.current = {
      send: (d) => {
        send(d);
        if (!guided) term.focus();
      },
      copy: () => term.getSelection(),
    };
    if (!guided) term.focus();
    return () => {
      ro.disconnect();
      sock.close(1000);
      term.dispose();
    };
  }, [account, guided]);

  const status =
    state === "failed"
      ? "Could not reach Brine for the sign-in. Is Brine still running? Run `brine doctor` on that computer."
      : state === "ended" && !quiet
        ? "Sign-in closed"
        : state === "ended"
          ? "The sign-in closed before it showed anything. Run `brine doctor` on the computer running Brine."
          : slow
            ? "Still starting the sign-in container… The first time can take a few minutes (Podman prepares the image once)."
            : "Starting the sign-in…";

  const silent = ((state === "ended" || state === "failed") && quiet) || !!failedText;
  const box = (
    <div className="overflow-hidden rounded-[var(--r-md)] border border-[var(--line)] bg-[var(--term-bg)]">
      <div className="relative h-[300px] sm:h-[340px]">
        <div ref={host} className="xterm-host absolute inset-0 p-2" />
        {!guided && (state !== "live" || quiet) ? (
          <div className="pointer-events-none absolute inset-x-0 top-2 flex justify-center px-3" role="status">
            <span className="pop max-w-[440px] px-3 py-1.5 text-center text-[12px] text-[var(--t2)]">{status}</span>
          </div>
        ) : null}
      </div>
      <div className="flex items-center gap-1.5 border-t border-[var(--line)] bg-[var(--panel)] px-2 py-1.5">
        <button
          type="button"
          className="btn ghost sm"
          disabled={state !== "live"}
          onClick={() => {
            navigator.clipboard
              ?.readText()
              .then((t) => io.current.send(t.trim()))
              .catch(() => {});
          }}
        >
          <Icon name="paste" size={13} /> Paste
        </button>
        <button
          type="button"
          className="btn ghost sm"
          disabled={state !== "live"}
          onClick={() => io.current.send("\r")}
        >
          Enter
        </button>
        <span className="flex-1" />
        <button
          type="button"
          className="btn ghost sm"
          onClick={() => {
            const t = io.current.copy();
            if (!t) return;
            copy(t.replace(/\s+/g, ""));
          }}
          title={copyTitle(copyState, "Copy selection")}
        >
          <CopyLabel state={copyState} label="Copy selection" />
        </button>
      </div>
    </div>
  );

  const back = silent ? (
    <button type="button" className="btn wide" onClick={() => endRef.current()}>
      Back
    </button>
  ) : null;

  if (!guided)
    return (
      <div className="space-y-3">
        {box}
        {back}
      </div>
    );

  const live = state === "live" && !quiet;
  const guide = failedText
    ? failedText
    : state !== "live" || quiet
      ? status
      : stuck
        ? "Still not connected. Open “Show terminal” below to see what the sign-in says."
        : sent
          ? "Code sent. Finishing the sign-in…"
          : link
            ? "Open the sign-in page, approve, then paste the code it shows."
            : "Getting the sign-in link…";

  return (
    <div className="space-y-3">
      <p className="sub" role="status">
        {guide}
      </p>
      {link && live && !sent ? (
        <a className="btn primary lg wide" href={link} target="_blank" rel="noopener noreferrer">
          <Icon name="ext" size={15} /> Open sign-in page
        </a>
      ) : null}
      {failedText ? null : (
        <form
          className="flex items-center gap-1.5"
          onSubmit={(e) => {
            e.preventDefault();
            const c = code.replace(/\s+/g, "");
            if (!c) return;
            io.current.send(c);
            // A separate Enter, after the CLI has taken the text.
            setTimeout(() => io.current.send("\r"), 150);
            setCode("");
            setSent(true);
            setStuck(false);
          }}
        >
          <input
            className="field mono min-w-0 flex-1"
            value={code}
            onChange={(e) => setCode(e.target.value)}
            placeholder={codeField}
            aria-label={codeField}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            disabled={!live}
          />
          <button type="submit" className="btn primary" disabled={!live || !code.trim()}>
            Send
          </button>
        </form>
      )}
      {back}
      <details className="sub">
        <summary className="cursor-pointer">Show terminal</summary>
        <div className="mt-2">{box}</div>
      </details>
    </div>
  );
}
