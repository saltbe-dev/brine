import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Calling, callee, Mascot } from "./mascot";

/** This device's motion setting, as matchMedia would answer it. */
const motion = (reduce: boolean) =>
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: reduce && q.includes("reduce"),
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
afterEach(() => vi.unstubAllGlobals());

describe("callee", () => {
  it("calls Chip for its memory tools while Chip is on", () => {
    for (const t of ["memory_search", "memory_related", "memory_write", "memory_timeline", "memory_forget"])
      expect(callee(t, true)).toBe("chip");
    expect(callee("mcp__brine__memory_search", true)).toBe("chip");
  });
  it("calls Brine for everything else, and for memory while Chip is off", () => {
    expect(callee("memory_search", false)).toBe("brine");
    expect(callee("create_session", true)).toBe("brine");
    expect(callee("memory_searching", true)).toBe("brine");
    expect(callee(undefined, true)).toBe("brine");
  });
});

describe("Mascot", () => {
  it("draws each mascot in SVG, with no image file", () => {
    for (const who of ["brine", "chip"] as const) {
      const html = renderToStaticMarkup(<Mascot who={who} />);
      expect(html).toContain(`mascot-${who}`);
      expect(html).toContain("<svg");
      expect(html).not.toMatch(/<img|url\(["']?[^#)]/);
    }
  });
  it("moves only while busy, and never with reduced motion", () => {
    motion(false);
    expect(renderToStaticMarkup(<Mascot who="brine" />)).not.toContain("busy");
    expect(renderToStaticMarkup(<Mascot who="brine" busy />)).toContain('class="mascot mascot-brine busy"');
    motion(true);
    const still = renderToStaticMarkup(<Mascot who="brine" busy />);
    expect(still).toContain('class="mascot mascot-brine still"');
    expect(still).not.toContain("busy");
  });
});

describe("Calling", () => {
  it("says who it calls, with three dots and a chevron", () => {
    motion(false);
    const brine = renderToStaticMarkup(<Calling who="brine" />);
    expect(brine).toContain("Calling Brine");
    expect(brine).toContain('role="status"');
    expect(brine.match(/<i><\/i>/g)?.length).toBe(3);
    expect(brine).toContain("calling-chev");
    const chip = renderToStaticMarkup(<Calling who="chip" />);
    expect(chip).toContain("Calling Chip");
    expect(chip).toContain("mascot-chip");
    expect(chip).toContain("calling-chip");
  });
  it("opens the call's details from the chevron when it has them", () => {
    motion(false);
    const shut = renderToStaticMarkup(<Calling who="chip" onToggle={() => {}} />);
    expect(shut).toMatch(/^<button[^>]*aria-expanded="false"/);
    expect(shut).not.toContain("calling-chev open");
    const open = renderToStaticMarkup(<Calling who="chip" open onToggle={() => {}} />);
    expect(open).toContain('aria-expanded="true"');
    expect(open).toContain("calling-chev open");
    expect(renderToStaticMarkup(<Calling who="brine" />)).not.toContain("<button");
  });
  it("keeps the dots still with reduced motion", () => {
    motion(true);
    const html = renderToStaticMarkup(<Calling who="brine" />);
    expect(html).toContain('class="calling calling-brine still"');
    expect(html).toContain("mascot mascot-brine still");
  });
});
