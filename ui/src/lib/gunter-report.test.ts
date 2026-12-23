import { describe, expect, it } from "vitest";
import { findingPlace, reportFile, reportMarkdown } from "./gunter-report";

describe("Gunter's report as a file", () => {
  it("has the grade, each finding with its fix, and what was checked", () => {
    const md = reportMarkdown({
      name: "api",
      grade: "D",
      generated: "2026-12-23T12:00:00Z",
      counts: { high: 1 },
      findings: [
        { id: "1", severity: "high", title: "SQL\nfrom strings", file: "a.go", line: 3, fix: "use ```args```" },
      ],
      checklist: [{ id: "GA-01", title: "Injection", coverage: "static rules", open: 1 }],
      notes: ["no OSV copy"],
    });
    expect(md).toContain("**Grade: D**");
    expect(md).toContain("### [High] SQL from strings");
    expect(md).toContain("a.go:3");
    expect(md).toContain("````\nuse ```args```\n````");
    expect(md).toContain("GA-01 Injection: static rules");
    expect(md).toContain("no OSV copy");
  });

  it("says when nothing is open", () => {
    expect(reportMarkdown({ findings: null })).toContain("No open problems in what was checked.");
  });

  it("names the file without paths or markup", () => {
    expect(reportFile("../My App<b>", "2026-12-23T12:00:00Z")).toBe("gunter-my-app-b-2026-12-23.md");
    expect(reportFile("///")).toBe("gunter-report.md");
  });

  it("places a finding in a file or at an address", () => {
    expect(findingPlace({ id: "1", file: "a.go" })).toBe("a.go");
    expect(findingPlace({ id: "1", target: "GET http://localhost" })).toBe("GET http://localhost");
  });
});
