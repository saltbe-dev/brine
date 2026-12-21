import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";

vi.stubGlobal("window", { addEventListener: () => {} });
const {
  applyNote,
  bridge,
  readSettingsMessage,
  reviewClosedMessage,
  bridgeProblem,
  limitText,
  readConnectMessage,
  projectOfPath,
  readPickRepoMessage,
  readSendMessage,
  returnedMessage,
  stepStates,
  OPEN_STEPS,
} = await import("./bridge");

describe("readSendMessage", () => {
  const win = {};
  const ui = "https://brine.example:7436";
  const ev = (data: unknown, origin = ui, source: unknown = win) => ({ data, origin, source });
  it("reads Send to Brine from Vicent's frame only", () => {
    expect(readSendMessage(ev({ vicentSend: { project: "p-1" } }), ui, win)).toBe("p-1");
    expect(readSendMessage(ev({ vicentSend: { project: "p-1" } }, "https://evil.test"), ui, win)).toBeNull();
    expect(readSendMessage(ev({ vicentSend: { project: "p-1" } }, ui, {}), ui, win)).toBeNull();
    expect(readSendMessage(ev({ vicentSend: { project: "p-1" } }), null, win)).toBeNull();
    for (const bad of ["", "../x", "a/b", "a".repeat(65), 7, null])
      expect(readSendMessage(ev({ vicentSend: { project: bad } }), ui, win)).toBeNull();
    expect(readSendMessage(ev({ vicent: "ready" }), ui, win)).toBeNull();
    expect(readSendMessage(ev("vicentSend"), ui, win)).toBeNull();
  });
  it("answers with the contract's message", () => {
    expect(returnedMessage("p-1")).toEqual({ vicentReturned: { project: "p-1" } });
  });
});

describe("bridgeProblem", () => {
  it("reads the code and what comes with it", () => {
    const e = (body: unknown) => new ApiError("msg", 409, body);
    expect(bridgeProblem(e({ code: "unsent", project: "p1", path: "/p/p1", files: ["a", 3] }))).toEqual({
      code: "unsent",
      project: "p1",
      path: "/p/p1",
      files: ["a"],
    });
    expect(bridgeProblem(e({ code: "settings", files: [{ name: ".env", vars: ["API_URL"] }, { x: 1 }] }))).toEqual({
      code: "settings",
      files: [{ name: ".env", vars: ["API_URL"] }],
    });
    expect(bridgeProblem(e({ code: "session-off", state: "paused" }))).toEqual({
      code: "session-off",
      state: "paused",
    });
    expect(bridgeProblem(e({ code: "old" }))).toEqual({ code: "old", message: "msg" });
    expect(bridgeProblem(new Error("boom"))).toEqual({ code: "error", message: "boom" });
  });
});

describe("reviews", () => {
  const n = (project: string, state: "ready" | "accepted") => ({
    project,
    session: "s",
    session_name: "web",
    files: 2,
    conflicts: 0,
    by: "agent",
    state,
  });
  it("keeps the ready ones", () => {
    const a = applyNote([], n("p1", "ready"));
    expect(a.map((r) => r.project)).toEqual(["p1"]);
    expect(applyNote(applyNote(a, n("p2", "ready")), n("p1", "accepted")).map((r) => r.project)).toEqual(["p2"]);
  });
  it("finds the project in Vicent's address", () => {
    expect(projectOfPath("/vicent/p/p-1")).toBe("p-1");
    expect(projectOfPath("/vicent/p/p-1/x")).toBe("p-1");
    expect(projectOfPath("/vicent/projects")).toBeNull();
    expect(projectOfPath("/vicent/p/%2e%2e%2f")).toBeNull();
    expect(projectOfPath("/vicent/p/%")).toBeNull();
  });
  it("shows the steps done and the one now", () => {
    expect(stepStates(OPEN_STEPS, "copying")).toEqual(["done", "done", "now", "todo", "todo", "todo"]);
    expect(stepStates(OPEN_STEPS, null)[0]).toBe("now");
  });
});

describe("readPickRepoMessage", () => {
  const win = {};
  const ok = { origin: "https://v.example:7436", source: win, data: { vicentPickRepo: { project: "abc_1-2" } } };
  it("takes the frame's own ask", () => {
    expect(readPickRepoMessage(ok, "https://v.example:7436", win)).toBe("abc_1-2");
  });
  it("refuses another origin, another window, odd ids", () => {
    expect(readPickRepoMessage({ ...ok, origin: "https://evil" }, "https://v.example:7436", win)).toBeNull();
    expect(readPickRepoMessage({ ...ok, source: {} }, "https://v.example:7436", win)).toBeNull();
    expect(readPickRepoMessage(ok, null, win)).toBeNull();
    for (const project of ["../x", "", 5, "a/b"])
      expect(
        readPickRepoMessage({ ...ok, data: { vicentPickRepo: { project } } }, "https://v.example:7436", win),
      ).toBeNull();
  });
});

describe("readConnectMessage", () => {
  const win = {};
  const ev = (cli: unknown, origin = "https://v.example") => ({
    origin,
    source: win,
    data: { vicentConnect: { cli } },
  });
  it("takes a known CLI from the frame only", () => {
    expect(readConnectMessage(ev("codex"), "https://v.example", win)).toBe("codex");
    expect(readConnectMessage(ev("codex", "https://evil"), "https://v.example", win)).toBeNull();
    for (const cli of ["github", "../x", 3, ""])
      expect(readConnectMessage(ev(cli), "https://v.example", win)).toBeNull();
  });
});

describe("limitText", () => {
  it("says who and when, or nothing", () => {
    expect(limitText({ id: "r", state: "done" })).toBe("");
    expect(limitText({ id: "r", state: "limit", cli: "codex" })).toBe(
      "Codex reached its usage limit, so Vicent stopped. When it works again is not known.",
    );
    expect(limitText({ id: "r", state: "limit", cli: "claude", resets_at: 1797880850000 }, "en-US")).toMatch(
      /^Claude Code reached its usage limit, so Vicent stopped\. It works again .*\d:\d\d/,
    );
  });
});

describe("the settings question and the closed review", () => {
  const win = {};
  const ev = (data: unknown, origin = "https://v.example") => ({ origin, source: win, data });
  it("asks again only for the frame's own message", () => {
    expect(readSettingsMessage(ev({ type: "vicentSettings", project: "p-1" }), "https://v.example", win)).toBe("p-1");
    expect(
      readSettingsMessage(ev({ type: "vicentSettings", project: "p-1" }, "https://evil"), "https://v.example", win),
    ).toBeNull();
    expect(
      readSettingsMessage({ ...ev({ type: "vicentSettings", project: "p-1" }), source: {} }, "https://v.example", win),
    ).toBeNull();
    expect(readSettingsMessage(ev({ type: "vicentSettings", project: "../x" }), "https://v.example", win)).toBeNull();
    expect(readSettingsMessage(ev({ type: "other", project: "p-1" }), "https://v.example", win)).toBeNull();
  });
  it("tells Vicent the review closed, and only that", () => {
    const got: object[] = [];
    bridge.setReply((m) => got.push(m));
    bridge.closedWithout("p-1");
    bridge.returned("p-2");
    bridge.setReply(null);
    expect(got).toEqual([reviewClosedMessage("p-1"), returnedMessage("p-2")]);
    expect(reviewClosedMessage("p-1")).toEqual({ type: "brineReviewClosed", project: "p-1" });
  });
});
