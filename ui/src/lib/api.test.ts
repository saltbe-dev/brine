import { describe, expect, it } from "vitest";
import { wsURL } from "./api";

describe("wsURL", () => {
  it("follows the page scheme", () => {
    expect(wsURL("/api/v1/events", { protocol: "http:", host: "127.0.0.1:7433" })).toBe(
      "ws://127.0.0.1:7433/api/v1/events",
    );
    expect(wsURL("/x", { protocol: "https:", host: "brine.example.ts.net" })).toBe("wss://brine.example.ts.net/x");
  });
});

describe("missing session image", () => {
  it("recognises the runtimes' raw complaints", async () => {
    const { isMissingImageText, imageNotReady } = await import("./api");
    expect(isMissingImageText("pull access denied for brine-base, repository does not exist")).toBe(true);
    expect(isMissingImageText("Unable to find image 'x' locally")).toBe(true);
    expect(isMissingImageText("bind source path does not exist")).toBe(false);
    expect(imageNotReady("brine-base:dev")).toContain("brine-base:dev");
  });
});
