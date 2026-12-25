import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ChatMessage, ChatPart } from "../lib/chat";

vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {}, location: { pathname: "/" } });
vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }));
const { BrineReply, UserBubble } = await import("./brine");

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
  it("keeps Calling Chip on screen for a quick call that finished while live", () => {
    // Calls to Chip often end before the chat draws them running.
    const html = reply([{ type: "tool", name: "memory_search", status: "done", input: "{}", output: "[]" }]);
    expect(html).toContain("Calling Chip");
    expect(html).toContain("calling-dots");
  });
  it("shows a finished call to Chip with Chip's resting mascot and what Chip did", () => {
    const html = reply(
      [{ type: "tool", name: "memory_write", status: "done", input: "{}", output: "ok" }],
      true,
      false,
    );
    expect(html).toContain("Chip kept a note");
    expect(html).toContain("mascot-chip");
    expect(html).not.toContain("calling-dots");
    expect(html).not.toContain("Calling Chip");
    const failed = reply([{ type: "tool", name: "memory_search", status: "error", input: "{}" }], true, false);
    expect(failed).toContain("Chip could not answer");
  });
  it("shows a finished memory call as Brine's card while Chip is off", () => {
    const html = reply(
      [{ type: "tool", name: "memory_search", status: "done", input: "{}", output: "[]" }],
      false,
      false,
    );
    expect(html).toContain("tool-card done");
    expect(html).not.toContain("Chip");
  });
});

describe("UserBubble", () => {
  it("shows the tools the message was sent with, then its text", () => {
    const m: ChatMessage = {
      id: "u1",
      thread_id: "t1",
      role: "user",
      created_at: 0,
      parts: [
        { type: "text", text: "best GPU?" },
        { type: "mode", name: "web" },
        { type: "mode", name: "research" },
        { type: "mode", name: "nonsense" },
      ],
    };
    const html = renderToStaticMarkup(<UserBubble m={m} />);
    expect(html).toMatch(/tool-chip static[^]*Search the web[^]*Deep research[^]*best GPU\?/);
    expect(html).not.toContain("nonsense");
  });
});
