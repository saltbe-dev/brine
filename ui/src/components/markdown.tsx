// Markdown as React elements, for Brine's replies and for text a session or
// Gunter wrote (a fix's summary, a task's review). The parser returns a tree,
// never HTML, so nothing in the text can inject markup.
import { useMemo, type ReactNode } from "react";
import { parseMarkdown, type Block, type Inline } from "../lib/markdown";
import { useCopy } from "../lib/use-copy";
import { CopyLabel, copyTitle } from "./copy";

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

export function Markdown({ src, caret }: { src: string; caret?: boolean }) {
  const blocks = useMemo(() => parseMarkdown(src), [src]);
  const c = caret ? <span className="caret" aria-hidden /> : null;
  if (blocks.length === 0) return caret ? <p className="chat-md">{c}</p> : null;
  return <div className="chat-md">{blocks.map((b, i) => renderBlock(b, i, i === blocks.length - 1 ? c : null))}</div>;
}
