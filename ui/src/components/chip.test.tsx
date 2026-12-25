import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ChipStatus } from "../lib/api";

vi.stubGlobal("window", { addEventListener: () => {} });
const { chipState, ChipView } = await import("./chip");

const base: ChipStatus = {
  available: true,
  enabled: true,
  signed_in: true,
  scope: true,
  products: ["chip"],
  has_chip: true,
  active: true,
  url: "https://chip.example.test/",
  account_page: "https://auth.example.test/account",
  health: { reachable: true, vault: "online" },
};
const none = () => {};
const view = (st: ChipStatus, readOnly = false) =>
  renderToStaticMarkup(<ChipView st={st} busy={false} readOnly={readOnly} onToggle={none} onSignIn={none} />);

describe("chipState", () => {
  it("follows the switch, the sign-in, the product and the vault", () => {
    expect(chipState({ ...base, enabled: false })).toBe("off");
    expect(chipState({ ...base, signed_in: false })).toBe("sign-in");
    expect(chipState({ ...base, scope: false })).toBe("grant");
    expect(chipState({ ...base, has_chip: false, products: [] })).toBe("no-chip");
    expect(chipState({ ...base, health: undefined })).toBe("checking");
    expect(chipState({ ...base, health: { reachable: false, vault: "unknown" } })).toBe("unreachable");
    expect(chipState({ ...base, health: { reachable: true, vault: "offline" } })).toBe("vault-offline");
    expect(chipState(base)).toBe("online");
  });
  it("knows when Brine keeps the notes", () => {
    const here = { ...base, vault: { state: "connecting" as const, size: 0 } };
    expect(chipState({ ...here, health: { reachable: true, vault: "offline" } })).toBe("vault-connecting");
    expect(chipState({ ...here, vault: { state: "replaced", size: 10 } })).toBe("replaced");
    expect(chipState({ ...here, vault: { state: "connected", size: 10 } })).toBe("online");
    expect(chipState({ ...here, vault: { state: "old-server", size: 10 } })).toBe("old-server");
  });
});

describe("ChipView", () => {
  it("offers to turn Chip on, off by default", () => {
    const html = view({ ...base, enabled: false, active: false, health: undefined });
    expect(html).toContain("Use Chip");
    expect(html).not.toContain("Open Chip");
    expect(html).not.toContain("own notes stay");
  });
  it("opens Chip's tab while it is used, never another window, and says Brine's notes stay", () => {
    const html = view(base);
    expect(html).toContain("Stop using Chip");
    expect(html).toContain("Open Chip");
    expect(html).not.toContain('href="https://chip.example.test/"');
    expect(html).not.toContain('target="_blank"');
    expect(html).toContain("own notes stay on this computer");
  });
  it("says when the vault is offline", () => {
    expect(view({ ...base, health: { reachable: true, vault: "offline" } })).toContain("chip-vault is offline");
  });
  it("says the notes are kept here, sealed, with no content", () => {
    const html = view({ ...base, vault: { state: "connected", size: 2048, last_sync: "2026-12-22T15:00:00Z" } });
    expect(html).toContain("Notes kept on this computer, sealed");
    expect(html).toContain("Connected to Chip.");
    expect(html).toContain("2 KB on disk");
    expect(html).toContain("last sync");
    expect(view(base)).not.toContain("Notes kept on this computer");
  });
  it("says when another computer took the notes over", () => {
    const html = view({ ...base, vault: { state: "replaced", size: 0 } });
    expect(html).toContain("Another computer took over this account&#x27;s notes. Stop using Chip");
    expect(html).not.toContain("chip-vault is offline");
  });
  it("waits for Chip's update when its server is older than this Brine", () => {
    const html = view({
      ...base,
      health: { reachable: true, vault: "offline" },
      vault: { state: "old-server", size: 0 },
    });
    expect(html).toContain("Chip&#x27;s server is older than this Brine: it will work after its update. Until then");
    expect(html).toContain("c-wait");
    expect(html).not.toContain("Brine is connecting to Chip");
  });
  it("shows Chip's mascot, moving only while Chip is on", () => {
    expect(view(base)).toMatch(/class="mascot mascot-chip busy m-live"/);
    expect(view({ ...base, enabled: false, active: false })).toMatch(/class="mascot mascot-chip"/);
  });
  it("does not blame chip-vault while Brine is connecting", () => {
    const html = view({
      ...base,
      health: { reachable: true, vault: "offline" },
      vault: { state: "connecting", size: 0 },
    });
    expect(html).toContain("Brine is connecting to Chip");
    expect(html).not.toContain("chip-vault is offline");
  });
  it("points to the Saltbe account when it has no Chip", () => {
    const html = view({ ...base, has_chip: false, active: false, products: [] });
    expect(html).toContain("has no Chip");
    expect(html).toContain('href="https://auth.example.test/account"');
    expect(html).not.toContain("Open Chip");
  });
  it("says until when the notes can be exported once Chip ended, and opens the tab for it", () => {
    const st = { ...base, has_chip: false, active: false, products: [], export: { until: "2027-01-21T12:00:00Z" } };
    expect(chipState(st)).toBe("export");
    const html = view(st);
    expect(html).toContain("Your Chip subscription ended. Until");
    expect(html).toContain("2027");
    expect(html).toContain("Open Chip");
    expect(html).toContain('href="https://auth.example.test/account"');
    expect(html).not.toContain("On: sessions use Chip");
  });
  it("asks for a new sign-in without the chip scope, and a viewer cannot change anything", () => {
    const html = view({ ...base, scope: false, has_chip: false, active: false }, true);
    expect(html).toContain("Sign in again");
    expect(html.match(/disabled=""/g)?.length).toBe(2);
  });
});
