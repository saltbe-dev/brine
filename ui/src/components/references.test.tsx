import { describe, expect, it } from "vitest";
import { referenceChoices } from "./references";

describe("referenceChoices", () => {
  const projects = [{ id: "p1", name: "site", host_path: "/x" }];
  const repos = [
    { full_name: "me/site", private: false, project: "site" },
    { full_name: "me/design-system", private: true, account: "gh1" },
  ];
  it("lists Brine's projects, then GitHub repositories that are not one", () => {
    const c = referenceChoices(projects, repos, "");
    expect(c.map((x) => x.source)).toEqual([
      { kind: "project", id: "p1" },
      { kind: "github", id: "me/design-system", account: "gh1" },
    ]);
  });
  it("searches", () => {
    expect(referenceChoices(projects, repos, "DESIGN").map((x) => x.label)).toEqual(["me/design-system"]);
  });
});
