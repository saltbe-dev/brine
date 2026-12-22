import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import type { ChipStatus } from "./api";
import { CHIP_SANDBOX, chipView, readChipMessage, ticketMessage } from "./chip";

const base: ChipStatus = {
  available: true,
  enabled: true,
  signed_in: true,
  scope: true,
  products: ["chip"],
  has_chip: true,
  active: true,
};

describe("chipView", () => {
  it("frames Chip while it is used, and shows the showcase otherwise", () => {
    expect(chipView(null)).toEqual({ kind: "loading" });
    expect(chipView("off")).toEqual({ kind: "unavailable" });
    expect(chipView(base)).toEqual({ kind: "frame" });
    const off = { ...base, active: false };
    expect(chipView({ ...off, signed_in: false })).toEqual({ kind: "showcase", action: "sign-in" });
    expect(chipView({ ...off, enabled: false, scope: false })).toEqual({ kind: "showcase", action: "use" });
    expect(chipView({ ...off, scope: false })).toEqual({ kind: "showcase", action: "grant" });
    expect(chipView({ ...off, has_chip: false, products: [] })).toEqual({ kind: "showcase", action: "get" });
    expect(chipView({ ...off, enabled: false })).toEqual({ kind: "showcase", action: "use" });
  });
  it("frames Chip while the account may only export its notes", () => {
    const lost = { ...base, active: false, has_chip: false, products: [] };
    expect(chipView({ ...lost, export: { until: "2027-01-21T00:00:00Z", notes: "vault" } })).toEqual({ kind: "frame" });
    expect(chipView(lost)).toEqual({ kind: "showcase", action: "get" });
  });
});

describe("readChipMessage", () => {
  const frame = { name: "chip frame" };
  const origin = "https://chip.saltbe.cloud";
  const msg = (data: unknown, o = origin, source: unknown = frame) => ({ origin: o, source, data });
  it("takes Chip's messages from its frame and origin only", () => {
    expect(readChipMessage(msg({ type: "chip:ready" }), origin, frame)).toBe("ready");
    expect(readChipMessage(msg({ type: "chip:need-ticket" }), origin, frame)).toBe("need-ticket");
    expect(readChipMessage(msg({ type: "chip:open-account" }), origin, frame)).toBe("open-account");
    expect(readChipMessage(msg({ type: "chip:open-account" }, "https://evil.example"), origin, frame)).toBeNull();
    // Another window, even on Chip's origin; another origin, even from the frame.
    expect(readChipMessage(msg({ type: "chip:need-ticket" }, origin, { other: 1 }), origin, frame)).toBeNull();
    expect(readChipMessage(msg({ type: "chip:need-ticket" }, "https://evil.example"), origin, frame)).toBeNull();
    expect(readChipMessage(msg({ type: "chip:need-ticket" }, "null"), origin, frame)).toBeNull();
    // No frame yet, or nothing Chip says.
    expect(readChipMessage(msg({ type: "chip:ready" }), null, frame)).toBeNull();
    expect(readChipMessage(msg({ type: "chip:ready" }), origin, null)).toBeNull();
    expect(readChipMessage(msg("chip:ready"), origin, frame)).toBeNull();
    expect(readChipMessage(msg({ type: "chip:ticket", ticket: "x" }), origin, frame)).toBeNull();
  });
  it("answers with the bare ticket", () => {
    expect(ticketMessage("T1")).toEqual({ type: "chip:ticket", ticket: "T1" });
  });
});

describe("the frame", () => {
  it("lets Chip's page run, download and call its server, and nothing that leaves Brine", () => {
    expect(CHIP_SANDBOX.split(" ").sort()).toEqual(
      ["allow-downloads", "allow-forms", "allow-same-origin", "allow-scripts"].sort(),
    );
    expect(CHIP_SANDBOX).not.toContain("popups");
    expect(CHIP_SANDBOX).not.toContain("top-navigation");
  });
  const src = (f: string) => readFileSync(resolve(import.meta.dirname, f), "utf8");
  it("gets its address from Brine's daemon, never with the Saltbe token", () => {
    const tab = src("../components/chip-tab.tsx") + src("./chip.ts");
    expect(tab).toMatch(/api\s*\.chipEmbed\(\)/);
    expect(src("./api.ts")).toContain('"/api/v1/chip/embed"');
    expect(tab).not.toMatch(/access_?token|Authorization|Bearer|saltbe\.cloud/i);
    // The ticket goes to Chip's origin, never to "*".
    expect(tab).toMatch(/postMessage\(ticketMessage\(r\.ticket\),\s*origin\)/);
    expect(tab).not.toMatch(/postMessage\([^)]*"\*"/);
  });
  it("sits in the menu right under Vicent", () => {
    const shell = src("../components/shell.tsx");
    const vicent = shell.indexOf("<VicentNav ");
    const chip = shell.indexOf("<ChipNav ");
    expect(vicent).toBeGreaterThan(0);
    expect(chip).toBeGreaterThan(vicent);
    expect(shell.slice(vicent, chip).split("\n").length).toBe(2);
  });
});
