import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { Approval } from "../lib/api";
import type * as GunterModule0 from "../lib/gunter";
import type * as AgentModule0 from "../lib/agent";
import type { GunterStatus } from "../lib/gunter";

vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {} });
vi.stubGlobal("matchMedia", () => ({ matches: false }));
vi.mock("./shell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <main>{children}</main>,
  PageTitle: ({ children }: { children: React.ReactNode }) => <h1>{children}</h1>,
}));
vi.mock("../lib/me", () => ({ useReadOnly: () => false }));
let status: GunterStatus | null | "off" = null;
vi.mock("../lib/gunter", async (orig) => {
  const m = await orig<typeof GunterModule0>();
  return { ...m, useGunter: () => status };
});
let pending: Approval[] = [];
vi.mock("../lib/agent", async (orig) => {
  const m = await orig<typeof AgentModule0>();
  return { ...m, usePendingApprovals: () => ({ list: pending, reload: () => {} }) };
});
const { splitCommand, serverNameOK, secondsLeft, merge } = await import("../lib/gunter");
const { GunterPage, GunterNav } = await import("./gunter");
const { ApprovalDock } = await import("./agent");

const base: GunterStatus = {
  state: "ready",
  enabled: true,
  installed: true,
  version: "1.0.0",
  projects: [{ id: "p1", name: "<img src=x onerror=alert(1)>", path: "/home/me/api", mode: "find" }],
  servers: [{ name: "github", upstream: "https://mcp.example.test/<script>", has_token: true }],
  fix_cli: "claude",
  can_manage: true,
};

describe("the Gunter tab", () => {
  it("shows names and addresses from outside as plain text", () => {
    status = base;
    const html = renderToStaticMarkup(<GunterPage route={{ name: "gunter" }} onError={() => {}} />);
    expect(html).not.toContain("<img");
    expect(html).not.toContain("<script");
    expect(html).toContain("&lt;img src=x onerror=alert(1)&gt;");
    expect(html).toContain('aria-pressed="true"');
  });

  it("says when no release is pinned", () => {
    status = { ...base, state: "absent", installed: false, enabled: false, pinned: undefined };
    const html = renderToStaticMarkup(<GunterPage route={{ name: "gunter" }} onError={() => {}} />);
    expect(html).toContain("No Gunter release is pinned");
    expect(html).not.toContain("Install ");
  });

  it("is not in the menu of a Brine without it", () => {
    status = "off";
    expect(renderToStaticMarkup(<GunterNav current={false} go={() => {}} />)).toBe("");
    status = base;
    expect(renderToStaticMarkup(<GunterNav current={false} go={() => {}} />)).toContain("Gunter");
  });

  it("keeps the device's own fields when an event comes", () => {
    const s = merge(base, { state: "unreachable" });
    expect(s.can_manage).toBe(true);
    expect(s.state).toBe("unreachable");
  });
});

describe("Gunter's held calls in the approvals", () => {
  it("show the server's text as plain text, with the time left", () => {
    pending = [
      {
        id: "a1",
        actor: "gunter",
        action: "gunter_call",
        target: "github",
        summary: "Gunter holds a call to github",
        untrusted: 'delete_repo {"name":"<b>x</b>"}',
        status: "pending",
        created_at: new Date().toISOString(),
        expires_at: new Date(Date.now() + 90_000).toISOString(),
      },
    ];
    const html = renderToStaticMarkup(<ApprovalDock onError={() => {}} />);
    expect(html).toContain("Gunter holds a call");
    expect(html).toContain("&lt;b&gt;x&lt;/b&gt;");
    expect(html).not.toContain("<b>x</b>");
    expect(html).toMatch(/Denied on its own in 1:(2|3)\d/);
  });
});

describe("helpers", () => {
  it("splits a command without a shell", () => {
    expect(splitCommand('npx -y "my server" --flag')).toEqual(["npx", "-y", "my server", "--flag"]);
    expect(splitCommand("  a   b ")).toEqual(["a", "b"]);
    expect(splitCommand('a ""')).toEqual(["a", ""]);
  });

  it("takes Gunter's server names, not Brine's own", () => {
    expect(serverNameOK("github")).toBe(true);
    expect(serverNameOK("my_srv-2")).toBe(true);
    for (const bad of ["", "brine", "Browser", "a.b", "-x", "a b", "x".repeat(65)])
      expect(serverNameOK(bad)).toBe(false);
  });

  it("counts the seconds left", () => {
    expect(secondsLeft("2026-01-01T00:01:00Z", Date.parse("2026-01-01T00:00:00Z"))).toBe(60);
    expect(secondsLeft("2026-01-01T00:00:00Z", Date.parse("2026-01-01T00:01:00Z"))).toBe(0);
    expect(secondsLeft("nope")).toBe(0);
  });
});
