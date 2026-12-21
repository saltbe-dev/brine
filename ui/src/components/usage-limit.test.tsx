import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ChatOverview } from "../lib/chat";

vi.stubGlobal("window", { addEventListener: () => {} });
const { backAt, goOnWith, UsageLimit } = await import("./usage-limit");

const clis: ChatOverview["clis"] = [
  { id: "claude", name: "Claude Code", connected: true, limited: true },
  { id: "codex", name: "Codex", connected: true },
  { id: "gemini", name: "Gemini CLI", connected: false },
  { id: "antigravity", name: "Antigravity", connected: true, limited: true },
  { id: "local", name: "Local (beta)", connected: true },
];
const nothing = async () => {};

describe("goOnWith", () => {
  it("offers what is connected and not at its own limit", () => {
    expect(goOnWith("claude", clis).map((c) => c.id)).toEqual(["codex", "local"]);
    expect(goOnWith("codex", clis).map((c) => c.id)).toEqual(["local"]);
  });
});

describe("backAt", () => {
  const now = new Date(2026, 11, 21, 14, 0).getTime();
  it("says the time today, the day too on another, and nothing once it is over", () => {
    const today = backAt(new Date(2026, 11, 21, 16, 20).getTime(), now);
    expect(today).toMatch(/20/);
    expect(today).not.toMatch(/21|Dec/);
    expect(backAt(new Date(2026, 11, 25, 16, 20).getTime(), now)).toMatch(/25/);
    expect(backAt(now - 1, now)).toBe("");
    expect(backAt(undefined, now)).toBe("");
  });
});

describe("UsageLimit", () => {
  it("asks what to go on with", () => {
    const html = renderToStaticMarkup(<UsageLimit cli="claude" clis={clis} onContinue={nothing} />);
    expect(html).toContain("Claude Code reached its usage limit.");
    expect(html).toContain("Continue with Codex");
    expect(html).toContain("Continue with Local (beta)");
    expect(html).not.toContain("Continue with Claude Code");
    expect(html).not.toContain("Continue with Antigravity");
  });
  it("sends to the accounts when nothing else is left", () => {
    const html = renderToStaticMarkup(<UsageLimit cli="claude" clis={clis.slice(0, 1)} onContinue={nothing} />);
    expect(html).toContain("Open Accounts");
  });
  it("only tells in an older reply or on a view-only device", () => {
    expect(renderToStaticMarkup(<UsageLimit cli="claude" clis={clis} />)).not.toContain("<button");
  });
});
