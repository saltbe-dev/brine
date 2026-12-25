import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ChipStatus } from "../lib/api";
import type * as ApiModule0 from "../lib/api";

type ApiModule = typeof ApiModule0;

vi.stubGlobal("window", { addEventListener: () => {}, removeEventListener: () => {} });
vi.stubGlobal("matchMedia", () => ({ matches: false }));
// The page around it and the device are not what is tested here.
vi.mock("./shell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <main>{children}</main>,
  PageTitle: ({ children }: { children: React.ReactNode }) => <h1>{children}</h1>,
}));
let readOnly = false;
vi.mock("../lib/api", async (orig) => {
  const m = await orig<ApiModule>();
  return {
    ...m,
    api: {
      ...m.api,
      chipEmbed: () =>
        Promise.resolve({
          url: "https://chip.example.test/embed#ticket=T1",
          ticket: "T1",
          origin: "https://chip.example.test",
          expires_in: 60,
        }),
    },
  };
});
vi.mock("../lib/me", () => ({ useReadOnly: () => readOnly }));
const chip = await import("../lib/chip");
const { ChipPage, ChipHost } = await import("./chip-tab");

const base: ChipStatus = {
  available: true,
  enabled: true,
  signed_in: true,
  scope: true,
  products: ["chip"],
  has_chip: true,
  active: true,
  account_page: "https://auth.example.test/account",
};
const none = () => {};
const page = (st: ChipStatus) => {
  chip.setChipStatus(st);
  return renderToStaticMarkup(<ChipPage route={{ name: "chip" }} onError={none} />);
};

describe("ChipPage", () => {
  it("shows the showcase, its mascot moving, while Chip is not used", () => {
    const html = page({ ...base, enabled: false, active: false });
    expect(html).toContain("Memory for your agents");
    expect(html).toContain("Fewer tokens");
    expect(html).toContain("Use Chip");
    expect(html).toMatch(/class="mascot mascot-chip busy m-live chip-hero"/);
    expect(html).not.toContain("<iframe");
  });
  it("asks to sign in, or links to Saltbe's account page to get Chip", () => {
    expect(page({ ...base, signed_in: false, scope: false, active: false })).toContain("Sign in with Saltbe");
    const get = page({ ...base, has_chip: false, products: [], active: false });
    expect(get).toContain("Get Chip");
    expect(get).toContain('href="https://auth.example.test/account"');
  });
  it("opens Chip while it is used, with its mascot while it loads", () => {
    const html = page(base);
    expect(html).toContain("chip-slot");
    expect(html).toContain("Calling Chip");
    expect(html).not.toContain("Use Chip");
  });
  it("says when Brine, which keeps the notes, is connecting", () => {
    expect(page({ ...base, vault: { state: "connecting", size: 0 } })).toContain("is connecting to Chip");
    expect(page({ ...base, vault: { state: "connected", size: 0 } })).not.toContain("is connecting to Chip");
  });
  it("on a view-only device, offers nothing that changes the notes", () => {
    readOnly = true;
    const html = page({ ...base, enabled: false, active: false });
    expect(html).toMatch(/<button[^>]*disabled=""[^>]*>Use Chip/);
    expect(page(base)).toContain("Not on a view-only device");
    readOnly = false;
  });
  it("draws no frame before Brine has its address", () => {
    chip.setChipStatus(base);
    expect(renderToStaticMarkup(<ChipHost route={{ name: "chip" }} />)).toBe("");
  });
  it("frames Brine's address for Chip, sandboxed, hidden until Chip says it is ready", async () => {
    chip.setChipStatus(base);
    chip.chipFrame.open();
    await new Promise((r) => setTimeout(r, 0));
    const html = renderToStaticMarkup(<ChipHost route={{ name: "chip" }} />);
    expect(html).toContain('src="https://chip.example.test/embed#ticket=T1"');
    expect(html).toContain('sandbox="allow-scripts allow-same-origin allow-forms allow-downloads"');
    expect(html).toContain('referrerPolicy="no-referrer"');
    expect(html).toMatch(/opacity:0/);
    chip.chipFrame.drop();
  });
});
