import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ChatMessage, ChatPart } from "../lib/chat";

vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {}, location: { pathname: "/" } });
vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }));
const { BrineReply } = await import("./brine");

const reply = (parts: ChatPart[], chipOn = true, live = true) => {
  const m: ChatMessage = { id: "m1", thread_id: "t1", role: "assistant", parts, created_at: 0 };
  return renderToStaticMarkup(<BrineReply m={m} live={live} chipOn={chipOn} clis={[]} />);
};

describe("BrineReply", () => {
  it("keeps Brine's white cube, glowing while it works", () => {
    expect(reply([])).toMatch(/class="brine-avatar busy"[^]*brine-logo/);
    expect(reply([{ type: "text", text: "done" }], true, false)).toContain('class="brine-avatar"');
  });
  it("shows Brine's own calls as the running card and the working dots, with no mascot", () => {
    const html = reply([{ type: "tool", name: "create_session", status: "running", input: "{}" }]);
    expect(html).toContain("tool-card running");
    expect(html).toContain('class="spin"');
    expect(html).toContain('aria-label="Brine is working"');
    expect(html).not.toContain("mascot");
    expect(html).not.toContain("Calling");
    expect(reply([])).toContain('aria-label="Brine is working"');
  });
  it("shows Calling Chip with Chip's mascot for its memory tools while Chip is on", () => {
    const html = reply([{ type: "tool", name: "mcp__brine__memory_search", status: "running", input: "{}" }]);
    expect(html).toContain("Calling Chip");
    expect(html).toContain("mascot-chip");
    expect(html).not.toContain('aria-label="Brine is working"');
    expect(html).toContain("brine-avatar");
    // Chip off: Brine's own memory, Brine's own card.
    const off = reply([{ type: "tool", name: "memory_search", status: "running", input: "{}" }], false);
    expect(off).not.toContain("Calling Chip");
    expect(off).toContain("tool-card running");
  });
  it("shows a finished memory call as a card, like any other", () => {
    const html = reply([{ type: "tool", name: "memory_search", status: "done", input: "{}", output: "[]" }]);
    expect(html).toContain("tool-card done");
    expect(html).not.toContain("Calling Chip");
  });
});
