import { describe, expect, it, vi } from "vitest";

vi.stubGlobal("window", { addEventListener: () => {} });
const { keepsFrame, merge, pathFromLocation, readVicentMessage, routeFor, routeMessage, safePath, vicentMessage } =
  await import("./vicent");

describe("Vicent's address in Brine's", () => {
  it("round-trips the path inside Vicent", () => {
    expect(routeFor("/")).toBe("/vicent");
    expect(routeFor("/projects/p-1?tab=photo#x")).toBe("/vicent/projects/p-1?tab=photo#x");
    expect(pathFromLocation("/vicent", "")).toBe("/");
    expect(pathFromLocation("/vicent/", "")).toBe("/");
    expect(pathFromLocation("/vicent/projects/p-1", "?tab=photo")).toBe("/projects/p-1?tab=photo");
    for (const p of ["/", "/a", "/a/b?c=1"]) expect(pathFromLocation(routeFor(p), "")).toBe(p);
  });
  it("never leaves Vicent's origin", () => {
    for (const bad of [
      "//evil.test/x",
      "https://evil.test/",
      "javascript:alert(1)",
      "/\\evil.test",
      "x",
      "",
      "/a b",
      "/__brine/enter?t=1",
      "/" + "a".repeat(3000),
      42,
      null,
    ])
      expect(safePath(bad)).toBe("/");
    expect(safePath("/a/../b")).toBe("/b");
    expect(routeMessage("//evil.test")).toEqual({ brine: "route", path: "/" });
  });
});

describe("readVicentMessage", () => {
  const win = {};
  const ui = "https://brine.example:7436";
  const ev = (data: unknown, origin = ui, source: unknown = win) => ({ data, origin, source });
  it("reads only the contract's two messages", () => {
    expect(readVicentMessage(ev({ vicent: "ready" }), ui, win)).toEqual({ kind: "ready" });
    expect(readVicentMessage(ev({ vicent: "route", path: "/p/1" }), ui, win)).toEqual({ kind: "route", path: "/p/1" });
    expect(readVicentMessage(ev({ vicent: "route", path: "//evil.test" }), ui, win)).toEqual({
      kind: "route",
      path: "/",
    });
    expect(readVicentMessage(ev({ vicent: "navigate", url: "/x" }), ui, win)).toBeNull();
    expect(readVicentMessage(ev({ vicent: "route" }), ui, win)).toBeNull();
    expect(readVicentMessage(ev("ready"), ui, win)).toBeNull();
    expect(readVicentMessage(ev(null), ui, win)).toBeNull();
  });
  it("ignores other origins and other windows", () => {
    // The frames port (Vicent's previews) is a different origin: never trusted.
    expect(readVicentMessage(ev({ vicent: "ready" }, "https://brine.example:7437"), ui, win)).toBeNull();
    expect(readVicentMessage(ev({ vicent: "ready" }, ui, {}), ui, win)).toBeNull();
    expect(readVicentMessage(ev({ vicent: "ready" }), null, win)).toBeNull();
    expect(readVicentMessage(ev({ vicent: "ready" }), ui, null)).toBeNull();
  });
});

describe("status", () => {
  it("keeps this device's fields when an event has none", () => {
    const first = merge(null, { state: "ready", installed: true, can_manage: true, blocked: "cloudflare" });
    const next = merge(first, { state: "paused" });
    expect(next.state).toBe("paused");
    expect(next.can_manage).toBe(true);
    expect(next.blocked).toBe("cloudflare");
    expect(merge("off", { state: "absent" }).can_manage).toBe(false);
  });
  it("says what to do in every state", () => {
    expect(vicentMessage("no-account").action).toBe("accounts");
    expect(vicentMessage("unresponsive").action).toBe("restart");
    expect(vicentMessage("no-memory").action).toBe("retry");
    expect(vicentMessage("failed").action).toBe("retry");
    expect(vicentMessage("view-only").action).toBeUndefined();
    for (const s of ["preparing", "resuming", "paused", "cloudflare", "unavailable", "old-image"])
      expect(vicentMessage(s).text).not.toBe("");
  });
});

describe("keepsFrame", () => {
  it("keeps the frame only while the same Vicent runs", () => {
    expect(keepsFrame("ready")).toBe(true);
    expect(keepsFrame("paused")).toBe(true);
    for (const s of ["unresponsive", "resuming", "preparing", "off", "failed", "no-memory", undefined])
      expect(keepsFrame(s)).toBe(false);
  });
});
