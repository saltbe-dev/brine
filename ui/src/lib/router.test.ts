import { describe, expect, it, vi } from "vitest";

vi.stubGlobal("window", { addEventListener: () => {} });
const { filesPath, match, viewPath } = await import("./router");

describe("match", () => {
  it("routes", () => {
    expect(match("/")).toEqual({ name: "sessions", view: { kind: "all" } });
    expect(match("/auth")).toEqual({ name: "auth" });
    expect(match("/connect")).toEqual({ name: "connect" });
    expect(match("/pair")).toEqual({ name: "pair" });
    expect(match("/s/api-1")).toEqual({ name: "terminal", session: "api-1" });
    expect(match("/s/a%20b/")).toEqual({ name: "terminal", session: "a b" });
    expect(match("/tasks")).toEqual({ name: "tasks" });
    expect(match("/tasks/t-1a2b")).toEqual({ name: "task", id: "t-1a2b" });
    expect(match("/memory")).toEqual({ name: "memory", id: null });
    expect(match("/memory/m-1a2b")).toEqual({ name: "memory", id: "m-1a2b" });
    expect(match("/f/f-1")).toEqual({ name: "sessions", view: { kind: "folder", id: "f-1" } });
    expect(match("/settings")).toEqual({ name: "settings", tab: "accounts" });
    expect(match("/settings/accounts")).toEqual({ name: "settings", tab: "accounts" });
    expect(match("/settings/network")).toEqual({ name: "settings", tab: "network" });
    expect(match("/settings/memory")).toEqual({ name: "settings", tab: "memory" });
    expect(match("/settings/remotes")).toEqual({ name: "settings", tab: "notifications" });
    expect(match("/settings/nope")).toEqual({ name: "settings", tab: "accounts" });
    // The Saltbe account tab has no menu entry when the account is off, but
    // its page is where the sign-in comes back to.
    expect(match("/settings/account")).toEqual({ name: "settings", tab: "account" });
    expect(match("/brine")).toEqual({ name: "brine", tab: "chat", thread: null });
    expect(match("/brine/shell")).toEqual({ name: "brine", tab: "shell", thread: null });
    expect(match("/brine/c/t-1")).toEqual({ name: "brine", tab: "chat", thread: "t-1" });
    expect(match("/vicent")).toEqual({ name: "vicent" });
    expect(match("/vicent/projects/p-1")).toEqual({ name: "vicent" });
    expect(match("/chip")).toEqual({ name: "chip" });
    expect(match("/chip/anything")).toEqual({ name: "chip" });
    expect(match("/nope/x")).toEqual({ name: "sessions", view: { kind: "all" } });
  });
  it("round-trips views", () => {
    for (const p of ["/", "/live", "/unfiled", "/f/f-1", "/p/api"]) {
      const r = match(p);
      expect(r.name === "sessions" && viewPath(r.view)).toBe(p);
    }
  });
});

describe("the project's Files screen", () => {
  it("has a route of its own under the project", () => {
    expect(match("/p/my%20app/files")).toEqual({ name: "files", project: "my app" });
    expect(match("/p/my%20app")).toEqual({ name: "sessions", view: { kind: "project", name: "my app" } });
    expect(filesPath("my app")).toBe("/p/my%20app/files");
  });
});
