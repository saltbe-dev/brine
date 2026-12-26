import { describe, expect, it } from "vitest";
import { COMMON_COMMANDS, paletteEntries, savedWith, termKey, zoomed } from "./term-tools";
import { parsePrefs } from "./prefs";
import { userSessions, type Session } from "./sessions";

const key = (k: Partial<Parameters<typeof termKey>[0]>) => ({
  key: "",
  code: "",
  metaKey: false,
  ctrlKey: false,
  altKey: false,
  shiftKey: false,
  ...k,
});

describe("termKey", () => {
  it("takes Cmd on a Mac and leaves Ctrl to the shell", () => {
    expect(termKey(key({ code: "KeyF", key: "f", metaKey: true }), true)).toBe("find");
    expect(termKey(key({ code: "KeyF", key: "f", ctrlKey: true }), true)).toBeNull();
    expect(termKey(key({ key: "=", metaKey: true }), true)).toBe("bigger");
    expect(termKey(key({ key: "+", metaKey: true, shiftKey: true }), true)).toBe("bigger");
    expect(termKey(key({ key: "-", metaKey: true }), true)).toBe("smaller");
    expect(termKey(key({ key: "0", metaKey: true }), true)).toBe("reset");
    expect(termKey(key({ code: "KeyP", key: "p", metaKey: true, shiftKey: true }), true)).toBe("palette");
  });
  it("elsewhere wants Shift for find and the palette, so Ctrl+F and Ctrl+P stay the shell's", () => {
    expect(termKey(key({ code: "KeyF", key: "f", ctrlKey: true }), false)).toBeNull();
    expect(termKey(key({ code: "KeyF", key: "F", ctrlKey: true, shiftKey: true }), false)).toBe("find");
    expect(termKey(key({ code: "KeyP", key: "p", ctrlKey: true }), false)).toBeNull();
    expect(termKey(key({ code: "KeyP", key: "P", ctrlKey: true, shiftKey: true }), false)).toBe("palette");
    expect(termKey(key({ key: "=", ctrlKey: true }), false)).toBe("bigger");
    expect(termKey(key({ code: "KeyC", key: "c", ctrlKey: true }), false)).toBeNull();
    expect(termKey(key({ key: "=", ctrlKey: true, altKey: true }), false)).toBeNull();
  });
});

describe("zoom", () => {
  it("steps one px within 9 to 24, and resets", () => {
    expect(zoomed(13, "bigger")).toBe(14);
    expect(zoomed(24, "bigger")).toBe(24);
    expect(zoomed(9, "smaller")).toBe(9);
    expect(zoomed(20, "reset")).toBe(13);
    expect(parsePrefs(JSON.stringify({ termFontSize: 99 })).termFontSize).toBe(24);
    expect(parsePrefs(JSON.stringify({ termFontSize: "x" })).termFontSize).toBe(13);
  });
});

describe("palette", () => {
  const actions = [{ id: "find", label: "Find in the terminal", hint: "⌘F" }];
  it("lists actions, saved commands first, then the common ones", () => {
    const all = paletteEntries("", actions, ["npm test"], true);
    expect(all.map((e) => e.label)).toEqual(["Find in the terminal", "npm test", ...COMMON_COMMANDS]);
    expect(all[1]).toMatchObject({ run: "npm test", saved: true });
  });
  it("filters, and offers to run or save what is no command yet", () => {
    // "find" is a shell command too: it can still be run.
    expect(paletteEntries("find", actions, [], true).map((e) => e.id)).toEqual(["find", "run", "save"]);
    expect(paletteEntries("in the term", actions, [], false).map((e) => e.id)).toEqual(["find"]);
    const typed = paletteEntries("make dev", actions, [], true);
    expect(typed.map((e) => [e.id, e.hint])).toEqual([
      ["run", "Run"],
      ["save", "Save"],
    ]);
    expect(paletteEntries("git st", actions, [], true).map((e) => e.label)).toEqual(["git status", "git st", "git st"]);
  });
  it("offers no commands to a device that only watches", () => {
    expect(paletteEntries("", actions, ["npm test"], false).map((e) => e.id)).toEqual(["find"]);
    expect(paletteEntries("make", actions, [], false)).toEqual([]);
  });
  it("keeps saved commands newest first, once each", () => {
    expect(savedWith(["a", "b"], " b ")).toEqual(["b", "a"]);
    expect(savedWith(["a", "b"], "a", true)).toEqual(["b"]);
    expect(savedWith(["a"], "  ")).toEqual(["a"]);
    expect(parsePrefs(JSON.stringify({ termCommands: ["x", 3, " ", "y"] })).termCommands).toEqual(["x", "y"]);
  });
});

describe("userSessions", () => {
  it("leaves Brine's own machine out", () => {
    const s = (name: string, project: string) => ({ id: name, name, project }) as Session;
    expect(userSessions([s("brine", "brine-agent"), s("api-1", "api")]).map((x) => x.name)).toEqual(["api-1"]);
  });
});

describe("grepLines", async () => {
  const { grepLines } = await import("../components/term-tools");
  it("finds the matching lines with their numbers, case as asked", () => {
    const text = "one Alpha\ntwo\nthree alpha";
    expect(grepLines(text, "alpha", false).map((h) => [h.n, h.at])).toEqual([
      [1, 4],
      [3, 6],
    ]);
    expect(grepLines(text, "alpha", true).map((h) => h.n)).toEqual([3]);
    expect(grepLines(text, "", false)).toEqual([]);
    expect(grepLines("a\na\na", "a", false, 2)).toHaveLength(2);
  });
});
