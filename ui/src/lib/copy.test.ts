import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { copyText, copyWith, type CopyState } from "./clipboard";

// Brine opened over plain HTTP from another computer: no clipboard API, only
// the old execCommand way.
function plainHTTP(execOK: boolean) {
  const el = { value: "", style: { cssText: "" }, select() {}, remove() {} };
  vi.stubGlobal("navigator", {});
  vi.stubGlobal("document", {
    activeElement: null,
    createElement: () => el,
    body: { append() {} },
    execCommand: vi.fn(() => execOK),
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("copying", () => {
  it("copies over plain HTTP, where navigator.clipboard is missing", async () => {
    plainHTTP(true);
    expect(() => void navigator.clipboard.writeText("/workspace/a.ts")).toThrow(TypeError);
    expect(await copyText("/workspace/a.ts")).toBe(true);
  });

  it("says Copied only when it worked, and tells a failure", async () => {
    vi.useFakeTimers();
    const seen: CopyState[] = [];
    plainHTTP(true);
    expect(await copyWith("x", (s) => seen.push(s))).toBe(true);
    plainHTTP(false);
    expect(await copyWith("x", (s) => seen.push(s))).toBe(false);
    vi.runAllTimers();
    expect(seen).toEqual(["copied", "failed", "idle", "idle"]);
  });

  it("never throws, even with no document", async () => {
    vi.stubGlobal("navigator", {});
    vi.stubGlobal("document", undefined);
    expect(await copyText("x")).toBe(false);
  });

  it("every copy in the app goes through copyText", () => {
    const bad: string[] = [];
    const walk = (dir: string) => {
      for (const f of readdirSync(dir)) {
        const p = join(dir, f);
        if (statSync(p).isDirectory()) walk(p);
        else if (
          /\.tsx?$/.test(f) &&
          !/\.test\.|lib\/clipboard\.ts$/.test(p) &&
          /clipboard\??\.writeText/.test(readFileSync(p, "utf8"))
        )
          bad.push(p);
      }
    };
    walk(join(__dirname, ".."));
    expect(bad).toEqual([]);
  });
});
