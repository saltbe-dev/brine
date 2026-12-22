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
});

describe("ChipView", () => {
  it("offers to turn Chip on, off by default", () => {
    const html = view({ ...base, enabled: false, active: false, health: undefined });
    expect(html).toContain("Use Chip");
    expect(html).not.toContain("Open Chip");
    expect(html).not.toContain("own notes stay");
  });
  it("links to Chip while it is used, and says Brine's notes stay", () => {
    const html = view(base);
    expect(html).toContain("Stop using Chip");
    expect(html).toContain('href="https://chip.example.test/"');
    expect(html).toContain("own notes stay on this computer");
  });
  it("says when the vault is offline", () => {
    expect(view({ ...base, health: { reachable: true, vault: "offline" } })).toContain("chip-vault is offline");
  });
  it("points to the Saltbe account when it has no Chip", () => {
    const html = view({ ...base, has_chip: false, active: false, products: [] });
    expect(html).toContain("has no Chip");
    expect(html).toContain('href="https://auth.example.test/account"');
    expect(html).not.toContain("Open Chip");
  });
  it("asks for a new sign-in without the chip scope, and a viewer cannot change anything", () => {
    const html = view({ ...base, scope: false, has_chip: false, active: false }, true);
    expect(html).toContain("Sign in again");
    expect(html.match(/disabled=""/g)?.length).toBe(2);
  });
});
