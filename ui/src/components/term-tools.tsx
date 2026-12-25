import { cn } from "../brand";
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { paletteEntries, type PaletteEntry } from "../lib/term-tools";
import { Icon } from "./icons";

/** The terminal's find bar: Enter finds the next match, Shift+Enter the one before, Esc closes it. */
export function FindBar({
  onFind,
  onClose,
  onAll,
  results,
}: {
  /** Searches everything printed (OutputSearch), from the text typed so far. */
  onAll?: (query: string) => void;
  /** Finds query, forward or back; case: match case. */
  onFind: (query: string, back: boolean, caseSensitive: boolean) => void;
  onClose: () => void;
  /** The match shown and how many there are (-1: too many to count). */
  results: { index: number; count: number } | null;
}) {
  const [q, setQ] = useState("");
  const [matchCase, setMatchCase] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);
  const find = (back = false, query = q, c = matchCase) => {
    if (query) onFind(query, back, c);
  };
  return (
    <div className="term-find pop" role="search" aria-label="Find in the terminal">
      <Icon name="search" size={13} />
      <input
        ref={input}
        value={q}
        placeholder="Find"
        aria-label="Find"
        spellCheck={false}
        onChange={(e) => {
          setQ(e.target.value);
          find(false, e.target.value);
        }}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            find(e.shiftKey);
          } else if (e.key === "Escape") {
            e.preventDefault();
            onClose();
          }
        }}
      />
      <span className="n" aria-live="polite">
        {!q || !results ? "" : results.count === 0 ? "No results" : `${results.index + 1}/${results.count}`}
      </span>
      <button
        type="button"
        className={cn("icon-btn", matchCase && "on")}
        aria-pressed={matchCase}
        aria-label="Match case"
        title="Match case"
        onClick={() => {
          setMatchCase(!matchCase);
          find(false, q, !matchCase);
        }}
      >
        <span className="text-[11px] font-semibold">Aa</span>
      </button>
      <button
        type="button"
        className="icon-btn"
        aria-label="Previous match"
        title="Previous (Shift+Enter)"
        onClick={() => find(true)}
      >
        <Icon name="chev-d" size={13} className="rotate-180" />
      </button>
      <button type="button" className="icon-btn" aria-label="Next match" title="Next (Enter)" onClick={() => find()}>
        <Icon name="chev-d" size={13} />
      </button>
      {onAll ? (
        <button
          type="button"
          className="icon-btn"
          aria-label="Search all output"
          title="Search everything printed, not only the screen"
          onClick={() => onAll(q)}
        >
          <Icon name="layers" size={13} />
        </button>
      ) : null}
      <button type="button" className="icon-btn" aria-label="Close find" title="Close (Esc)" onClick={onClose}>
        <Icon name="x" size={13} />
      </button>
    </div>
  );
}

/**
 * The terminal's command palette: its actions, common commands and the ones
 * the person saved. Typing filters; a text that is no command can be run or
 * saved. Arrows move, Enter picks, Esc closes.
 */
export function TermPalette({
  actions,
  saved,
  canType,
  onRun,
  onAction,
  onSave,
  onRemove,
  onClose,
}: {
  actions: PaletteEntry[];
  saved: string[];
  /** This device can type (not view only). */
  canType: boolean;
  onRun: (cmd: string) => void;
  onAction: (id: string) => void;
  onSave: (cmd: string) => void;
  onRemove: (cmd: string) => void;
  onClose: () => void;
}) {
  const [q, setQ] = useState("");
  const [at, setAt] = useState(0);
  const list = useMemo(() => paletteEntries(q, actions, saved, canType), [q, actions, saved, canType]);
  const box = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);
  useEffect(() => setAt(0), [q]);
  useEffect(() => {
    box.current?.querySelector(`[data-i="${at}"]`)?.scrollIntoView({ block: "nearest" });
  }, [at]);
  const pick = (e: PaletteEntry | undefined) => {
    if (!e) return;
    onClose();
    if (e.id === "save") onSave(e.label);
    else if (e.run !== undefined) onRun(e.run);
    else onAction(e.id);
  };
  return createPortal(
    <div
      className="fixed inset-0 z-[80] flex items-start justify-center bg-black/40 px-3 pt-[12vh]"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="term-palette pop pop-in" role="dialog" aria-label="Terminal commands">
        <input
          ref={input}
          value={q}
          placeholder={canType ? "Type a command, or search" : "Search"}
          aria-label="Command"
          spellCheck={false}
          onChange={(e) => setQ(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              const n = list.length;
              if (n) setAt((i) => (i + (e.key === "ArrowDown" ? 1 : n - 1)) % n);
            } else if (e.key === "Enter") {
              e.preventDefault();
              pick(list[at]);
            } else if (e.key === "Escape") {
              e.preventDefault();
              onClose();
            }
          }}
        />
        <div ref={box} className="list" role="listbox" aria-label="Commands">
          {list.length === 0 ? <div className="empty">Nothing matches</div> : null}
          {list.map((e, i) => (
            <div
              key={e.id}
              data-i={i}
              role="option"
              aria-selected={i === at}
              className={cn("row", i === at && "on")}
              onPointerMove={() => setAt(i)}
              onClick={() => pick(e)}
            >
              <Icon name={e.run !== undefined ? "term" : e.id === "save" ? "pin" : "spark"} size={14} />
              <span className={cn("trunc flex-1", e.run !== undefined && "font-mono text-[12px]")}>{e.label}</span>
              {e.hint ? <span className="hint">{e.hint}</span> : null}
              {e.saved ? (
                <button
                  type="button"
                  className="x"
                  aria-label={`Remove ${e.label}`}
                  title="Remove from saved commands"
                  onClick={(ev) => {
                    ev.stopPropagation();
                    onRemove(e.label);
                  }}
                >
                  <Icon name="x" size={12} />
                </button>
              ) : null}
            </div>
          ))}
        </div>
        <div className="foot">
          <span className="kbd">↑↓</span> move · <span className="kbd">↵</span> run · <span className="kbd">esc</span>{" "}
          close
        </div>
      </div>
    </div>,
    document.body,
  );
}

/** Matching lines of a text: their number and where the match is. At most limit. */
export function grepLines(text: string, query: string, caseSensitive: boolean, limit = 500) {
  const out: { n: number; line: string; at: number }[] = [];
  if (!query) return out;
  const q = caseSensitive ? query : query.toLowerCase();
  const lines = text.split("\n");
  for (let i = 0; i < lines.length && out.length < limit; i++) {
    const line = lines[i]!;
    const at = (caseSensitive ? line : line.toLowerCase()).indexOf(q);
    if (at >= 0) out.push({ n: i + 1, line, at });
  }
  return out;
}

/**
 * Search through everything the terminal printed (its scrollback, not only
 * the screen): the matching lines, and a click copies one.
 */
export function OutputSearch({
  load,
  initial,
  onCopy,
  onClose,
}: {
  load: () => Promise<string>;
  initial: string;
  onCopy: (line: string) => void;
  onClose: () => void;
}) {
  const [text, setText] = useState<string | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const [q, setQ] = useState(initial);
  const [matchCase, setMatchCase] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
    load()
      .then(setText)
      .catch((e: Error) => setFailed(e.message));
  }, []); // loaded once, when opened
  const hits = useMemo(() => grepLines(text ?? "", q, matchCase), [text, q, matchCase]);
  const total = text ? text.split("\n").length : 0;
  return createPortal(
    <div
      className="fixed inset-0 z-[80] flex items-start justify-center bg-black/40 px-3 pt-[10vh]"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="term-palette term-output pop pop-in" role="dialog" aria-label="Search all output">
        <div className="flex items-center border-b border-[var(--line)] pr-2">
          <input
            ref={input}
            value={q}
            placeholder="Search everything printed"
            aria-label="Search all output"
            spellCheck={false}
            className="!border-0"
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                e.preventDefault();
                onClose();
              }
            }}
          />
          <button
            type="button"
            className={cn("icon-btn", matchCase && "on")}
            aria-pressed={matchCase}
            aria-label="Match case"
            title="Match case"
            onClick={() => setMatchCase(!matchCase)}
          >
            <span className="text-[11px] font-semibold">Aa</span>
          </button>
          <button type="button" className="icon-btn" aria-label="Close" title="Close (Esc)" onClick={onClose}>
            <Icon name="x" size={13} />
          </button>
        </div>
        <div className="list" role="list">
          {failed ? <div className="empty">{failed}</div> : null}
          {!failed && text === null ? <div className="empty">Reading the output…</div> : null}
          {text !== null && q && hits.length === 0 ? <div className="empty">No results</div> : null}
          {hits.map((h) => (
            <button
              key={h.n}
              type="button"
              role="listitem"
              className="row out"
              title="Copy this line"
              onClick={() => onCopy(h.line)}
            >
              <span className="ln">{h.n}</span>
              <span className="trunc flex-1 font-mono text-[12px]">
                {h.line.slice(0, h.at)}
                <mark>{h.line.slice(h.at, h.at + q.length)}</mark>
                {h.line.slice(h.at + q.length)}
              </span>
            </button>
          ))}
        </div>
        <div className="foot">
          {text === null ? "" : q ? `${hits.length >= 500 ? "500+" : hits.length} of ${total} lines` : `${total} lines`}{" "}
          · click a line to copy it
        </div>
      </div>
    </div>,
    document.body,
  );
}
