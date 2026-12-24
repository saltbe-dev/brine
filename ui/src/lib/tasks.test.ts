import { describe, expect, it } from "vitest";
import {
  actionsFor,
  applyTask,
  duration,
  groupTasks,
  lineKind,
  waitingOnYou,
  type Task,
  type TaskStatus,
} from "./tasks";

const NOW = Date.parse("2026-12-11T12:00:00Z");
const at = (minAgo: number) => new Date(NOW - minAgo * 60_000).toISOString();

function task(id: string, status: TaskStatus, created: number, extra: Partial<Task> = {}): Task {
  return {
    id,
    project_id: "p-1",
    title: id,
    prompt: id,
    cli: "claude",
    status,
    session_id: "",
    timeout_min: 60,
    pr_url: "",
    summary: "",
    error: "",
    created_at: at(created),
    updated_at: at(created),
    ...extra,
  };
}

describe("groupTasks", () => {
  const list = [
    task("q2", "queued", 5),
    task("q1", "queued", 10),
    task("r1", "running", 1),
    task("n1", "needs_you", 30),
    task("v2", "review", 20),
    task("v1", "review", 40),
    task("a1", "approved", 100, { finished_at: at(60) }),
    task("d1", "discarded", 100, { finished_at: at(5) }),
    task("f1", "failed", 100, { finished_at: at(30) }),
    task("old", "approved", 20_000, { finished_at: at(8 * 24 * 60) }),
  ];
  const g = groupTasks(list, NOW);

  it("puts each status in its group", () => {
    expect(g.needs.map((t) => t.id)).toEqual(["n1"]);
    expect(g.review.map((t) => t.id)).toEqual(["v1", "v2"]);
    expect(g.active.map((t) => t.id)).toEqual(["r1", "q1", "q2"]); // running first, then the queue in order
    expect(g.done.map((t) => t.id)).toEqual(["d1", "f1", "a1"]); // newest first
  });

  it("keeps only the last 7 days of done tasks", () => {
    expect([...g.needs, ...g.review, ...g.active, ...g.done].some((t) => t.id === "old")).toBe(false);
  });

  it("counts what waits on the user", () => {
    expect(waitingOnYou(list)).toBe(3);
  });
});

describe("actionsFor", () => {
  it("enables the review buttons per status", () => {
    expect(actionsFor("review")).toEqual({ approve: true, changes: true, discard: true });
    expect(actionsFor("needs_you")).toEqual({ approve: false, changes: true, discard: true });
    expect(actionsFor("running")).toEqual({ approve: false, changes: false, discard: true });
    expect(actionsFor("queued")).toEqual({ approve: false, changes: false, discard: true });
    expect(actionsFor("failed")).toEqual({ approve: false, changes: false, discard: true });
    expect(actionsFor("approved")).toEqual({ approve: false, changes: false, discard: false });
    expect(actionsFor("discarded")).toEqual({ approve: false, changes: false, discard: false });
  });
});

describe("helpers", () => {
  it("says how long a run took", () => {
    expect(duration({})).toBe("");
    expect(duration({ started_at: at(0.5), finished_at: at(0) }, NOW)).toBe("30 s");
    expect(duration({ started_at: at(12), finished_at: at(0) }, NOW)).toBe("12 min");
    expect(duration({ started_at: at(65) }, NOW)).toBe("1 h 5 min");
    expect(duration({ started_at: at(120), finished_at: at(0) }, NOW)).toBe("2 h");
  });

  it("colours diff lines by their first character", () => {
    expect(lineKind("+added")).toBe("add");
    expect(lineKind("-removed")).toBe("del");
    expect(lineKind(" context")).toBe("ctx");
    expect(lineKind("\\ No newline at end of file")).toBe("note");
    expect(lineKind("")).toBe("ctx");
  });

  it("applies events and keeps the names they leave out", () => {
    const list = [task("t1", "running", 5, { project: "api", session: "api-3" })];
    const next = applyTask(list, task("t1", "review", 5, { summary: "Done." }));
    expect(next).toHaveLength(1);
    expect(next[0]).toMatchObject({ status: "review", summary: "Done.", project: "api", session: "api-3" });
    expect(applyTask(next, task("t2", "queued", 0))).toHaveLength(2);
  });
});

describe("taskErrorText", () => {
  it("puts the not-on-GitHub answer in plain words", async () => {
    const { taskErrorText, isNotGitHubError } = await import("./tasks");
    const raw = "conflict: project shop's origin is not on GitHub; only GitHub is supported";
    expect(isNotGitHubError(raw)).toBe(true);
    expect(taskErrorText(raw)).not.toContain("conflict:");
    expect(taskErrorText("disk full")).toBe("disk full");
  });
});
