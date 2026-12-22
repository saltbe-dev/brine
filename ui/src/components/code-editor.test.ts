import { Compartment, EditorSelection, EditorState } from "@codemirror/state";
import { describe, expect, it } from "vitest";
import { editorExtensions, hiddenRanges, toggleEnvKey } from "./code-editor";

const noop = () => {};

function state(doc: string, env: boolean, cursor = doc.length, onSave = noop) {
  return EditorState.create({
    doc,
    selection: EditorSelection.cursor(cursor),
    extensions: editorExtensions({ readOnly: false, env, onChange: noop, onSave }, new Compartment()),
  });
}
const texts = (s: EditorState) => hiddenRanges(s).map(([a, b]) => s.sliceDoc(a, b));

describe(".env values in the editor", () => {
  const doc = "# keys\nAPI_KEY=sk-123\nDEBUG=true\n";

  it("hides every value by default", () => {
    expect(texts(state(doc, true))).toEqual(["sk-123", "true"]);
  });

  it("shows the value on the cursor's line, to edit it", () => {
    const s = state(doc, true, doc.indexOf("sk-"));
    expect(texts(s)).toEqual(["true"]);
  });

  it("shows and hides one key with its eye, and keeps it shown through edits", () => {
    let s = state(doc, true).update({ effects: toggleEnvKey.of("API_KEY") }).state;
    expect(texts(s)).toEqual(["true"]);
    s = s.update({ changes: { from: 0, insert: "X=1\n" } }).state;
    expect(texts(s)).toEqual(["1", "true"]);
    s = s.update({ effects: toggleEnvKey.of("API_KEY") }).state;
    expect(texts(s)).toEqual(["1", "sk-123", "true"]);
  });

  it("leaves other files alone", () => {
    expect(() => hiddenRanges(state(doc, false))).toThrow();
  });

  it("never changes the text itself", () => {
    expect(state(doc, true).doc.toString()).toBe(doc);
  });
});
