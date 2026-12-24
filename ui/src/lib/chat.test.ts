import { describe, expect, it } from "vitest";
import { isSignedOutError } from "./chat";

describe("isSignedOutError", () => {
  it("recognises a CLI with no account", () => {
    expect(isSignedOutError("Not logged in · Please run /login")).toBe(true);
    expect(isSignedOutError("Invalid API key · Please run /login")).toBe(true);
    expect(isSignedOutError("Stopped.")).toBe(false);
    expect(isSignedOutError("the claude CLI failed (exit status 1)")).toBe(false);
  });
});
