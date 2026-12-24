import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { DiffFile, Task, TaskStatus } from "../lib/tasks";

vi.stubGlobal("window", { addEventListener: () => {} });
const { DiffFileView, ReviewActions, TaskInbox } = await import("./task-parts");
const { groupTasks } = await import("../lib/tasks");

const noop = () => {};

function buttons(status: TaskStatus, pushDefault = false): Record<string, boolean> {
  const html = renderToStaticMarkup(
    <ReviewActions
      status={status}
      busy={false}
      pushDefault={pushDefault}
      onApprove={noop}
      onChanges={noop}
      onDiscard={noop}
    />,
  );
  const out: Record<string, boolean> = {};
  for (const m of html.matchAll(/<button([^>]*)>(.*?)<\/button>/g)) {
    const label = m[2]!.replace(/<[^>]+>/g, "").trim();
    out[label] = !m[1]!.includes("disabled");
  }
  return out;
}

describe("<ReviewActions>", () => {
  it("offers all three buttons in review", () => {
    expect(buttons("review")).toEqual({ Approve: true, "Ask for changes": true, Discard: true });
  });

  it("only lets a waiting task be changed or discarded", () => {
    expect(buttons("needs_you")).toEqual({ Approve: false, "Ask for changes": true, Discard: true });
  });

  it("only lets a running or queued task be discarded", () => {
    expect(buttons("running")).toEqual({ Approve: false, "Ask for changes": false, Discard: true });
    expect(buttons("queued")).toEqual({ Approve: false, "Ask for changes": false, Discard: true });
  });

  it("disables everything once the task has ended", () => {
    expect(buttons("approved")).toEqual({ Approve: false, "Ask for changes": false, Discard: false });
    expect(buttons("discarded")).toEqual({ Approve: false, "Ask for changes": false, Discard: false });
  });

  it("says where Approve goes", () => {
    const html = (pushDefault: boolean) =>
      renderToStaticMarkup(
        <ReviewActions
          status="review"
          busy={false}
          pushDefault={pushDefault}
          onApprove={noop}
          onChanges={noop}
          onDiscard={noop}
        />,
      );
    expect(html(false)).toContain("Approve opens a pull request.");
    expect(html(true)).toContain("Approve pushes straight to the default branch.");
  });

  it("names the release Approve creates", () => {
    const html = renderToStaticMarkup(
      <ReviewActions
        status="review"
        busy={false}
        pushDefault
        release="v0.2.0"
        onApprove={noop}
        onChanges={noop}
        onDiscard={noop}
      />,
    );
    expect(html).toContain("Approve and release v0.2.0");
    expect(html).toContain("creates the tag v0.2.0.");
  });

  it("disables the buttons while an action runs", () => {
    const html = renderToStaticMarkup(
      <ReviewActions status="review" busy pushDefault={false} onApprove={noop} onChanges={noop} onDiscard={noop} />,
    );
    expect(html.match(/disabled/g)).toHaveLength(3);
  });
});

const t = (id: string, status: TaskStatus, extra: Partial<Task> = {}): Task => ({
  id,
  project_id: "p-1",
  title: `Title ${id}`,
  prompt: "",
  cli: "codex",
  status,
  session_id: "",
  timeout_min: 60,
  pr_url: "",
  summary: "",
  error: "",
  created_at: new Date().toISOString(),
  updated_at: new Date().toISOString(),
  ...extra,
});

describe("<TaskInbox>", () => {
  it("shows the four groups in order, and only those with tasks", () => {
    const now = Date.now();
    const groups = groupTasks(
      [t("a", "review"), t("b", "needs_you", { error: "timed out" }), t("c", "queued"), t("d", "approved")],
      now,
    );
    const html = renderToStaticMarkup(<TaskInbox groups={groups} now={now} projectName={() => "api"} />);
    const titles = [...html.matchAll(/aria-label="([^"]+)"/g)].map((m) => m[1]);
    expect(titles).toEqual(["Needs you", "Ready for review", "Running and queued", "Done (last 7 days)"]);
    expect(html).toContain("Title b");
    expect(html).toContain("timed out");
    expect(html).toContain("api · Codex");

    const some = groupTasks([t("a", "review")], now);
    const one = renderToStaticMarkup(<TaskInbox groups={some} now={now} projectName={() => ""} />);
    expect([...one.matchAll(/aria-label="([^"]+)"/g)].map((m) => m[1])).toEqual(["Ready for review"]);
  });
});

describe("<DiffFileView>", () => {
  const f: DiffFile = {
    path: "src/app.ts",
    status: "modified",
    added: 1,
    removed: 1,
    hunks: [{ header: "@@ -1,2 +1,2 @@", lines: [" keep", "-old", "+new"] }],
  };

  it("is collapsed to its name and counts", () => {
    const html = renderToStaticMarkup(<DiffFileView f={f} open={false} onToggle={noop} />);
    expect(html).toContain("src/app.ts");
    expect(html).toContain("+1");
    expect(html).toContain('aria-expanded="false"');
    expect(html).not.toContain("diff-line");
  });

  it("colours added and removed lines when open", () => {
    const html = renderToStaticMarkup(<DiffFileView f={f} open onToggle={noop} />);
    expect(html).toContain('class="diff-line del">-old');
    expect(html).toContain('class="diff-line add">+new');
    expect(html).toContain('class="diff-line ctx"> keep');
    expect(html).toContain('class="diff-line hunk">@@ -1,2 +1,2 @@');
  });

  it("lists binary and too-large files without their content", () => {
    const bin = renderToStaticMarkup(
      <DiffFileView
        f={{ path: "logo.png", status: "added", added: 0, removed: 0, binary: true }}
        open
        onToggle={noop}
      />,
    );
    expect(bin).toContain("binary");
    expect(bin).toContain("listed, not shown");
    const big = renderToStaticMarkup(
      <DiffFileView
        f={{ path: "huge.json", status: "modified", added: 9, removed: 0, too_large: true }}
        open
        onToggle={noop}
      />,
    );
    expect(big).toContain("open the session");
  });

  it("escapes what the diff holds", () => {
    const evil: DiffFile = { ...f, hunks: [{ header: "@@", lines: ['+<img src=x onerror="alert(1)">'] }] };
    const html = renderToStaticMarkup(<DiffFileView f={evil} open onToggle={noop} />);
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img");
  });
});

describe("<ReviewActions> for a project that is not on GitHub", () => {
  it("offers a local merge and says so", () => {
    const html = renderToStaticMarkup(
      <ReviewActions
        status="review"
        busy={false}
        pushDefault={false}
        local
        onApprove={noop}
        onChanges={noop}
        onDiscard={noop}
      />,
    );
    expect(html).toContain("Merge here");
    expect(html).toContain("no GitHub remote");
    expect(html).not.toContain("opens a pull request");
  });
});
