// The Files tab's editor: CodeMirror 6, loaded only when a file is opened
// (files.tsx imports this module lazily), and each language only when a file
// needs it.
import { autocompletion, closeBrackets, closeBracketsKeymap, completionKeymap } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import {
  bracketMatching,
  HighlightStyle,
  indentOnInput,
  StreamLanguage,
  syntaxHighlighting,
  type LanguageSupport,
  type StreamParser,
} from "@codemirror/language";
import { highlightSelectionMatches, search, searchKeymap } from "@codemirror/search";
import { Compartment, EditorState, StateEffect, StateField, type Extension, type Range } from "@codemirror/state";
import {
  Decoration,
  drawSelection,
  EditorView,
  highlightActiveLine,
  highlightActiveLineGutter,
  keymap,
  lineNumbers,
  WidgetType,
  type DecorationSet,
} from "@codemirror/view";
import { tags as t } from "@lezer/highlight";
import { envValues, type Lang } from "../lib/workfiles";

async function legacy(p: Promise<StreamParser<unknown>>): Promise<Extension> {
  return StreamLanguage.define(await p);
}

/** The language's support, loaded on demand. */
export async function loadLanguage(l: Lang | null): Promise<Extension> {
  switch (l) {
    case "js":
    case "jsx":
    case "ts":
    case "tsx": {
      const { javascript } = await import("@codemirror/lang-javascript");
      return javascript({ jsx: l === "jsx" || l === "tsx", typescript: l === "ts" || l === "tsx" });
    }
    case "json":
      return (await import("@codemirror/lang-json")).json();
    case "css":
      return (await import("@codemirror/lang-css")).css();
    case "html":
      return (await import("@codemirror/lang-html")).html();
    case "markdown":
      return (await import("@codemirror/lang-markdown")).markdown();
    case "python":
      return (await import("@codemirror/lang-python")).python();
    case "yaml":
      return (await import("@codemirror/lang-yaml")).yaml();
    case "go":
      return (await import("@codemirror/lang-go")).go();
    case "rust":
      return (await import("@codemirror/lang-rust")).rust();
    case "sql":
      return ((await import("@codemirror/lang-sql")) as { sql: () => LanguageSupport }).sql();
    case "shell":
      return legacy(import("@codemirror/legacy-modes/mode/shell").then((m) => m.shell as StreamParser<unknown>));
    case "toml":
      return legacy(import("@codemirror/legacy-modes/mode/toml").then((m) => m.toml as StreamParser<unknown>));
    case "dockerfile":
      return legacy(
        import("@codemirror/legacy-modes/mode/dockerfile").then((m) => m.dockerFile as StreamParser<unknown>),
      );
    case "env":
      return legacy(
        import("@codemirror/legacy-modes/mode/properties").then((m) => m.properties as StreamParser<unknown>),
      );
    default:
      return [];
  }
}

// Colours come from the theme's CSS variables (styles.css: --syn-*), so the
// editor follows light, dark, navy and OLED.
const highlight = HighlightStyle.define([
  { tag: [t.keyword, t.operatorKeyword, t.modifier, t.controlKeyword], color: "var(--syn-kw)" },
  { tag: [t.string, t.special(t.string), t.regexp, t.attributeValue], color: "var(--syn-str)" },
  { tag: [t.number, t.bool, t.null, t.atom], color: "var(--syn-num)" },
  { tag: [t.comment, t.meta], color: "var(--syn-comment)", fontStyle: "italic" },
  { tag: [t.function(t.variableName), t.function(t.propertyName), t.labelName], color: "var(--syn-fn)" },
  { tag: [t.typeName, t.className, t.namespace, t.tagName], color: "var(--syn-type)" },
  { tag: [t.propertyName, t.attributeName, t.definition(t.propertyName)], color: "var(--syn-prop)" },
  { tag: [t.heading], color: "var(--syn-fn)", fontWeight: "600" },
  { tag: [t.link, t.url], color: "var(--syn-str)", textDecoration: "underline" },
  { tag: [t.emphasis], fontStyle: "italic" },
  { tag: [t.strong], fontWeight: "600" },
  { tag: [t.invalid], color: "var(--danger)" },
]);

const theme = EditorView.theme({
  "&": { height: "100%", color: "var(--t1)", backgroundColor: "var(--editor-bg)", fontSize: "var(--editor-size)" },
  ".cm-scroller": {
    fontFamily: "var(--mono)",
    fontVariantLigatures: "none",
    lineHeight: "1.6",
    overscrollBehavior: "contain",
  },
  ".cm-content": { caretColor: "var(--t1)", padding: "8px 0" },
  "&.cm-focused": { outline: "none" },
  ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--t1)", borderLeftWidth: "2px" },
  "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, ::selection": {
    backgroundColor: "var(--editor-sel) !important",
  },
  ".cm-gutters": { backgroundColor: "var(--editor-bg)", color: "var(--t4)", border: "none" },
  ".cm-lineNumbers .cm-gutterElement": { padding: "0 10px 0 14px", minWidth: "3ch" },
  ".cm-activeLine": { backgroundColor: "rgb(var(--ink) / 0.035)" },
  ".cm-activeLineGutter": { backgroundColor: "transparent", color: "var(--t2)" },
  ".cm-matchingBracket": { backgroundColor: "rgb(var(--ink) / 0.1)", outline: "none" },
  ".cm-selectionMatch": { backgroundColor: "rgb(var(--ink) / 0.08)" },
  ".cm-searchMatch": { backgroundColor: "color-mix(in srgb, var(--wait) 28%, transparent)" },
  ".cm-panels": { backgroundColor: "var(--panel)", color: "var(--t1)", borderColor: "var(--line)" },
  ".cm-panel.cm-search": { padding: "6px 10px", fontFamily: "inherit", fontSize: "12px" },
  ".cm-panel.cm-search input, .cm-panel.cm-search button": { fontFamily: "inherit", fontSize: "12px" },
  ".cm-tooltip": { backgroundColor: "var(--pop)", border: "1px solid var(--line-2)", borderRadius: "8px" },
  ".cm-env-mask": { color: "var(--t4)", letterSpacing: "1px", cursor: "text" },
  ".cm-env-eye": {
    display: "inline-flex",
    verticalAlign: "-3px",
    marginLeft: "10px",
    padding: "1px 3px",
    border: "0",
    borderRadius: "5px",
    background: "transparent",
    color: "var(--t4)",
    cursor: "pointer",
  },
  ".cm-env-eye:hover, .cm-env-eye[aria-pressed=true]": {
    color: "var(--t1)",
    backgroundColor: "rgb(var(--ink) / 0.08)",
  },
});

// .env values: hidden until their eye is pressed, or while the cursor is on
// their line (to edit one, you see it). Revealed keys are kept by name, so
// edits elsewhere do not hide them again.

/** Shows or hides the value of a key. */
export const toggleEnvKey = StateEffect.define<string>();

class MaskWidget extends WidgetType {
  override eq() {
    return true;
  }
  toDOM() {
    const s = document.createElement("span");
    s.className = "cm-env-mask";
    s.textContent = "••••••••";
    s.setAttribute("aria-label", "Hidden value");
    return s;
  }
}

const EYE = `<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.8 12S6 5.5 12 5.5 21.2 12 21.2 12 18 18.5 12 18.5 2.8 12 2.8 12z"/><circle cx="12" cy="12" r="2.8"/>`;
const EYE_OFF = `${EYE}<path d="M4 4l16 16"/>`;

class EyeWidget extends WidgetType {
  constructor(
    readonly key: string,
    readonly shown: boolean,
  ) {
    super();
  }
  override eq(o: EyeWidget) {
    return o.key === this.key && o.shown === this.shown;
  }
  toDOM(view: EditorView) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "cm-env-eye";
    b.setAttribute("aria-pressed", String(this.shown));
    b.setAttribute("aria-label", this.shown ? `Hide ${this.key}` : `Show ${this.key}`);
    b.title = this.shown ? "Hide the value" : "Show the value";
    b.innerHTML = (this.shown ? EYE_OFF : EYE) + "</svg>";
    b.onmousedown = (e) => e.preventDefault();
    b.onclick = () => view.dispatch({ effects: toggleEnvKey.of(this.key) });
    return b;
  }
  override ignoreEvent() {
    return true;
  }
}

interface EnvMask {
  shown: ReadonlySet<string>;
  deco: DecorationSet;
}

function envDeco(state: EditorState, shown: ReadonlySet<string>): DecorationSet {
  const text = state.doc.toString();
  const ranges: Range<Decoration>[] = [];
  const cursorLines = new Set(state.selection.ranges.map((r) => state.doc.lineAt(r.head).number));
  for (const v of envValues(text)) {
    const open = shown.has(v.key);
    if (!open && !cursorLines.has(state.doc.lineAt(v.from).number))
      ranges.push(Decoration.replace({ widget: new MaskWidget() }).range(v.from, v.to));
    ranges.push(Decoration.widget({ widget: new EyeWidget(v.key, open), side: 1 }).range(v.lineEnd));
  }
  return Decoration.set(ranges, true);
}

export const envMaskField = StateField.define<EnvMask>({
  create: (state) => ({ shown: new Set(), deco: envDeco(state, new Set()) }),
  update(v, tr) {
    let shown = v.shown;
    for (const e of tr.effects)
      if (e.is(toggleEnvKey)) {
        const s = new Set(shown);
        if (s.has(e.value)) s.delete(e.value);
        else s.add(e.value);
        shown = s;
      }
    if (shown === v.shown && !tr.docChanged && !tr.selection) return v;
    return { shown, deco: envDeco(tr.state, shown) };
  },
  provide: (f) => EditorView.decorations.from(f, (v) => v.deco),
});

/** The values hidden right now, as [from, to] offsets (for tests). */
export function hiddenRanges(state: EditorState): [number, number][] {
  const out: [number, number][] = [];
  state.field(envMaskField).deco.between(0, state.doc.length, (from, to, d) => {
    if (from !== to && (d.spec as { widget?: unknown }).widget instanceof MaskWidget) out.push([from, to]);
  });
  return out;
}

export interface EditorOptions {
  doc: string;
  lang: Lang | null;
  readOnly: boolean;
  /** Hide the values (a .env file). */
  env: boolean;
  onChange: (text: string) => void;
  onSave: () => void;
}

/** What the editor's state is made of; DOM-free, so tests can use it. */
export function editorExtensions(o: Omit<EditorOptions, "doc" | "lang">, lang: Compartment): Extension[] {
  return [
    lineNumbers(),
    highlightActiveLineGutter(),
    history(),
    drawSelection(),
    indentOnInput(),
    bracketMatching(),
    closeBrackets(),
    autocompletion({ activateOnTyping: false }),
    highlightActiveLine(),
    highlightSelectionMatches(),
    search({ top: true }),
    syntaxHighlighting(highlight),
    theme,
    EditorState.tabSize.of(2),
    EditorState.readOnly.of(o.readOnly),
    EditorView.editable.of(!o.readOnly),
    EditorView.contentAttributes.of({ autocapitalize: "off", autocorrect: "off", spellcheck: "false" }),
    lang.of([]),
    o.env ? envMaskField : [],
    keymap.of([
      {
        key: "Mod-s",
        preventDefault: true,
        run: () => {
          o.onSave();
          return true;
        },
      },
      ...closeBracketsKeymap,
      ...defaultKeymap,
      ...searchKeymap,
      ...historyKeymap,
      ...completionKeymap,
      indentWithTab,
    ]),
    EditorView.updateListener.of((u) => {
      if (u.docChanged) o.onChange(u.state.doc.toString());
    }),
  ];
}

/** Makes an editor in parent; the language arrives when it has loaded. */
export function createEditor(parent: HTMLElement, o: EditorOptions): EditorView {
  const lang = new Compartment();
  const view = new EditorView({
    parent,
    state: EditorState.create({ doc: o.doc, extensions: editorExtensions(o, lang) }),
  });
  void loadLanguage(o.lang)
    .then((ext) => {
      if (!view.dom.isConnected && !parent.isConnected) return;
      view.dispatch({ effects: lang.reconfigure(ext) });
    })
    .catch(() => {
      /* Plain text, then. */
    });
  return view;
}

/** Replaces the whole text (a reload from disk), keeping the cursor where it can. */
export function setText(view: EditorView, text: string): void {
  if (view.state.doc.toString() === text) return;
  const head = Math.min(view.state.selection.main.head, text.length);
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text }, selection: { anchor: head } });
}
