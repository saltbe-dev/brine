import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { FilesState } from "../lib/workfiles";

vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {} });
const { DraftBar } = await import("./files");

const noop = () => {};
const state = (o: Partial<FilesState> = {}): FilesState => ({
  project: "app",
  default: "main",
  base: "a",
  main: "a",
  behind: 0,
  changes: [],
  ...o,
});

function bar(s: FilesState | null, o: { readOnly?: boolean; dirty?: boolean } = {}) {
  return renderToStaticMarkup(
    <DraftBar
      state={s}
      readOnly={!!o.readOnly}
      busy={false}
      dirty={!!o.dirty}
      onReview={noop}
      onDiscard={noop}
      onBringIn={noop}
    />,
  );
}
const button = (html: string, label: string) => {
  const m = [...html.matchAll(/<button([^>]*)>(.*?)<\/button>/g)].find(
    (x) => x[2]!.replace(/<[^>]+>/g, "").trim() === label,
  );
  return m ? { disabled: m[1]!.includes("disabled") } : null;
};

describe("<DraftBar>", () => {
  it("says main is up to date with no draft, and offers nothing to send", () => {
    const html = bar(state());
    expect(html).toContain("Up to date with main");
    expect(button(html, "Ask for main")).toBeNull();
  });

  it("counts the changes not sent and offers the review", () => {
    const html = bar(
      state({
        changes: [
          { path: "a", status: "modified" },
          { path: "b", status: "added" },
        ],
      }),
    );
    expect(html).toContain("2 changes not sent");
    expect(button(html, "Ask for main")).toEqual({ disabled: false });
    expect(button(html, "Discard")).toEqual({ disabled: false });
  });

  it("names the project's own default branch", () => {
    const html = bar(state({ default: "trunk", changes: [{ path: "a", status: "modified" }] }));
    expect(button(html, "Ask for trunk")).not.toBeNull();
  });

  it("asks to bring main in when it moved on", () => {
    const html = bar(state({ behind: 2, changes: [{ path: "a", status: "modified" }] }));
    expect(html).toContain("main has 2 new commits.");
    expect(button(html, "Bring them in")).toEqual({ disabled: false });
  });

  it("keeps Send closed while there are conflicts or unsaved edits", () => {
    const c = bar(state({ changes: [{ path: "README.md", status: "conflict" }] }));
    expect(c).toContain("1 file changed both on main and in your draft");
    expect(button(c, "Ask for main")).toEqual({ disabled: true });
    expect(
      button(bar(state({ changes: [{ path: "a", status: "modified" }] }), { dirty: true }), "Ask for main"),
    ).toEqual({
      disabled: true,
    });
  });

  it("offers nothing to a view-only device", () => {
    const html = bar(state({ behind: 1, changes: [{ path: "a", status: "modified" }] }), { readOnly: true });
    expect(button(html, "Ask for main")).toBeNull();
    expect(button(html, "Bring them in")).toBeNull();
    expect(html).toContain("1 change not sent");
  });
});
