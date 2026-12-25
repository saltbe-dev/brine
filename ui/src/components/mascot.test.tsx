import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Calling, callsChip, chipDone, Mascot } from "./mascot";

/** This device's motion setting, as matchMedia would answer it. */
const motion = (reduce: boolean) =>
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: reduce && q.includes("reduce"),
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
afterEach(() => vi.unstubAllGlobals());

describe("callsChip", () => {
  it("is Chip's memory tools while Chip is on", () => {
    for (const t of ["memory_search", "memory_related", "memory_write", "memory_timeline", "memory_forget"])
      expect(callsChip(t, true)).toBe(true);
    expect(callsChip("mcp__brine__memory_search", true)).toBe(true);
  });
  it("is nothing else, and not memory while Chip is off", () => {
    expect(callsChip("memory_search", false)).toBe(false);
    expect(callsChip("create_session", true)).toBe(false);
    expect(callsChip("memory_searching", true)).toBe(false);
    expect(callsChip(undefined, true)).toBe(false);
  });
});

describe("Mascot", () => {
  it("draws Chip's mascot in SVG, with no image file", () => {
    const html = renderToStaticMarkup(<Mascot />);
    expect(html).toContain("mascot-chip");
    expect(html).toContain("<svg");
    expect(html).not.toMatch(/<img|url\(["']?[^#)]/);
  });
  it("moves only while busy, and never with reduced motion", () => {
    motion(false);
    expect(renderToStaticMarkup(<Mascot />)).not.toContain("busy");
    expect(renderToStaticMarkup(<Mascot busy />)).toContain('class="mascot mascot-chip busy m-live"');
    motion(true);
    const still = renderToStaticMarkup(<Mascot busy />);
    expect(still).toContain('class="mascot mascot-chip still"');
    expect(still).not.toContain("busy");
  });
});

describe("chipDone", () => {
  it("says what Chip did, under any prefix", () => {
    expect(chipDone("mcp__brine__memory_search", false)).toBe("Chip searched the notes");
    expect(chipDone("memory_write", false)).toBe("Chip kept a note");
    expect(chipDone("memory_write", true)).toBe("Chip could not answer");
  });
});

describe("Calling", () => {
  it("says it calls Chip, with three dots and a chevron", () => {
    motion(false);
    const html = renderToStaticMarkup(<Calling />);
    expect(html).toContain("Calling Chip");
    expect(html).toContain('role="status"');
    expect(html.match(/<i><\/i>/g)?.length).toBe(3);
    expect(html).toContain("calling-chev");
    expect(html).toContain("mascot-chip");
    expect(html).toContain("calling-chip");
    expect(html).not.toContain("Brine");
  });
  it("opens the call's details from the chevron when it has them", () => {
    motion(false);
    const shut = renderToStaticMarkup(<Calling onToggle={() => {}} />);
    expect(shut).toMatch(/^<button[^>]*aria-expanded="false"/);
    expect(shut).not.toContain("calling-chev open");
    const open = renderToStaticMarkup(<Calling open onToggle={() => {}} />);
    expect(open).toContain('aria-expanded="true"');
    expect(open).toContain("calling-chev open");
    expect(renderToStaticMarkup(<Calling />)).not.toContain("<button");
  });
  it("keeps the dots still with reduced motion", () => {
    motion(true);
    const html = renderToStaticMarkup(<Calling />);
    expect(html).toContain('class="calling calling-chip still"');
    expect(html).toContain("mascot mascot-chip still");
  });
});
