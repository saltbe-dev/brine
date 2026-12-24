import { describe, expect, it } from "vitest";
import {
  activityText,
  applyEvent,
  attentionFirst,
  chipOf,
  folderOf,
  folderScope,
  formatMem,
  phaseOf,
  sortSessions,
  type Session,
} from "./sessions";

const s = (over: Partial<Session>): Session => ({
  id: "s-1",
  project_id: "p-1",
  project: "api",
  name: "api-1",
  cli: "claude",
  status: "creating",
  branch: "brine/api-1",
  created_by: "user",
  created_at: "2026-12-10T10:00:00Z",
  updated_at: "2026-12-10T10:00:00Z",
  ...over,
});

describe("applyEvent", () => {
  it("adds, updates (keeping stats) and deletes", () => {
    let m: ReadonlyMap<string, Session> = new Map();
    m = applyEvent(m, { seq: 1, type: "session.updated", time: "", data: s({}) });
    expect(m.get("s-1")?.status).toBe("creating");
    m = new Map([["s-1", { ...m.get("s-1")!, stats: { CPUPercent: 3, MemBytes: 1, MemLimit: 2 } }]]);
    m = applyEvent(m, { seq: 2, type: "session.updated", time: "", data: s({ status: "running" }) });
    expect(m.get("s-1")?.status).toBe("running");
    expect(m.get("s-1")?.stats?.CPUPercent).toBe(3);
    m = applyEvent(m, { seq: 3, type: "session.deleted", time: "", data: { id: "s-1", name: "api-1" } });
    expect(m.size).toBe(0);
  });
  it("ignores unknown events without copying", () => {
    const m = new Map<string, Session>();
    expect(applyEvent(m, { seq: 1, type: "project.added", time: "" })).toBe(m);
  });
});

describe("sortSessions", () => {
  it("puts the newest first", () => {
    const m = new Map([
      ["a", s({ id: "a", name: "a", created_at: "2026-01-01T00:00:00Z" })],
      ["b", s({ id: "b", name: "b", created_at: "2026-02-01T00:00:00Z" })],
    ]);
    expect(sortSessions(m).map((x) => x.name)).toEqual(["b", "a"]);
  });
});

describe("formatMem", () => {
  it("uses MiB and GiB", () => {
    expect(formatMem(300 << 20)).toBe("300 MiB");
    expect(formatMem(3 * (1 << 30))).toBe("3.0 GiB");
  });
});

describe("trash and folders", () => {
  it("drops a session that moves to the trash", () => {
    let m: ReadonlyMap<string, Session> = new Map([["s-1", s({ status: "running" })]]);
    m = applyEvent(m, { seq: 1, type: "session.updated", time: "", data: s({ status: "trashed" }) });
    expect(m.size).toBe(0);
  });
  it("files a session under its own folder, else its project's", () => {
    const projects = [{ id: "p-1", name: "api", host_path: "/x", folder_id: "f-p" }];
    expect(folderOf(s({}), projects)).toBe("f-p");
    expect(folderOf(s({ folder_id: "f-s" }), projects)).toBe("f-s");
    expect(folderOf(s({ project_id: "p-2" }), projects)).toBe("");
  });
  it("scopes a folder to its children", () => {
    const f = (id: string, parent_id = "") => ({ id, name: id, parent_id, position: 0, created_at: "" });
    expect([...folderScope("a", [f("a"), f("b", "a"), f("c")])].sort()).toEqual(["a", "b"]);
  });
});

describe("attention", () => {
  it("drives the chip of a running session", () => {
    expect(chipOf({ status: "running", cli: "claude", attention: "waiting" }).kind).toBe("waiting");
    expect(chipOf({ status: "running", cli: "claude", attention: "done" }).label).toBe("Done");
    expect(chipOf({ status: "running", cli: "claude" }).label).toBe("Running");
    expect(chipOf({ status: "paused", cli: "claude", attention: "waiting" }).kind).toBe("paused");
  });
  it("is cleared by an event without it", () => {
    const base = { id: "s1", status: "running", attention: "done" } as unknown as Session;
    const m = applyEvent(new Map([["s1", base]]), {
      seq: 1,
      type: "session.updated",
      time: "",
      data: { id: "s1", status: "running" },
    });
    expect(m.get("s1")?.attention).toBeUndefined();
  });
});

describe("activity and phases", () => {
  it("reads tools as verbs", () => {
    expect(activityText({ tool: "Bash", detail: "npm test" })).toEqual({ verb: "$", detail: "npm test" });
    expect(activityText({ tool: "read_file", detail: "a.ts" }).verb).toBe("Read");
    expect(activityText({ tool: "mcp__github__create_issue" }).verb).toBe("github create_issue");
    expect(activityText({ tool: "SomethingNew" })).toEqual({ verb: "SomethingNew", detail: "" });
  });
  it("sorts the sessions waiting for you first and keeps the rest in order", () => {
    const mk = (name: string, attention?: "waiting" | "done", status: "running" | "paused" = "running") =>
      ({ name, status, attention }) as Session;
    const out = attentionFirst([mk("a"), mk("b", "waiting"), mk("c", "waiting", "paused"), mk("d", "done")]);
    expect(out.map((s) => s.name)).toEqual(["b", "a", "c", "d"]);
  });
  it("puts each session under one filter", () => {
    expect(phaseOf({ status: "running", attention: "waiting" })).toBe("waiting");
    expect(phaseOf({ status: "running", attention: "done" })).toBe("done");
    expect(phaseOf({ status: "running" })).toBe("working");
    expect(phaseOf({ status: "creating" })).toBe("working");
    expect(phaseOf({ status: "paused", attention: "waiting" })).toBe("paused");
    expect(phaseOf({ status: "error" })).toBe("stopped");
  });
});

describe("userProjects", () => {
  it("leaves out Brine's own workspace", async () => {
    const { userProjects } = await import("./sessions");
    expect(userProjects([{ name: "shop" }, { name: "brine-agent" }]).map((p) => p.name)).toEqual(["shop"]);
  });
});
