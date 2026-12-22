import { describe, expect, it } from "vitest";
import {
  draftLabel,
  envValues,
  hasMarkers,
  isDirty,
  isEnvFile,
  languageOf,
  nameProblem,
  opened,
  openReducer,
  sortEntries,
  type WorkFile,
} from "./workfiles";

const file = (content: string, version = content.length.toString(16).padStart(64, "0")): WorkFile => ({
  path: "src/a.ts",
  size: content.length,
  content,
  version,
});

describe("open file and the disk", () => {
  it("follows the disk when nothing is unsaved", () => {
    const o = openReducer(opened(file("a")), { t: "disk", file: file("bb") });
    expect(o.text).toBe("bb");
    expect(o.conflict).toBeUndefined();
    expect(isDirty(o)).toBe(false);
  });

  it("keeps the edits and shows a conflict when the disk moved on", () => {
    let o = openReducer(opened(file("a")), { t: "edit", text: "mine" });
    o = openReducer(o, { t: "disk", file: file("theirs") });
    expect(o.text).toBe("mine");
    expect(o.conflict).toEqual({ version: file("theirs").version, text: "theirs" });
    // Reload drops the edits for what is on disk.
    const r = openReducer(o, { t: "reload" });
    expect(r.text).toBe("theirs");
    expect(r.version).toBe(file("theirs").version);
    expect(isDirty(r)).toBe(false);
    // Overwriting is a save: it clears the conflict.
    const s = openReducer(o, { t: "saved", text: "mine", version: "v2" });
    expect(s.conflict).toBeUndefined();
    expect(isDirty(s)).toBe(false);
  });

  it("does nothing when the disk has the version it knows", () => {
    const o = openReducer(opened(file("a")), { t: "edit", text: "b" });
    expect(openReducer(o, { t: "disk", file: file("a") })).toBe(o);
  });

  it("says when the file was deleted under unsaved edits", () => {
    const o = openReducer(opened(file("a")), { t: "edit", text: "b" });
    expect(openReducer(o, { t: "disk", file: null }).conflict).toBe("gone");
    const clean = opened(file("a"));
    expect(openReducer(clean, { t: "disk", file: null })).toBe(clean);
  });

  it("stays dirty when typing went on during a save", () => {
    let o = openReducer(opened(file("a")), { t: "edit", text: "ab" });
    o = openReducer(o, { t: "edit", text: "abc" });
    o = openReducer(o, { t: "saved", text: "ab", version: "v" });
    expect(isDirty(o)).toBe(true);
  });
});

describe("envValues", () => {
  it("finds the values, not keys, comments or empty ones", () => {
    const text = '# comment\nA=1\nexport TOKEN = "s3cr et" \nEMPTY=\nURL=http://x#frag # note\n\nB=two';
    const got = envValues(text).map((v) => [v.key, text.slice(v.from, v.to)]);
    expect(got).toEqual([
      ["A", "1"],
      ["TOKEN", '"s3cr et"'],
      ["URL", "http://x#frag"],
      ["B", "two"],
    ]);
    const b = envValues(text).at(-1)!;
    expect(b.lineEnd).toBe(text.length);
  });

  it("copes with CRLF files", () => {
    const text = "A=1\r\nB=2\r\n";
    expect(envValues(text).map((v) => text.slice(v.from, v.to))).toEqual(["1", "2"]);
  });
});

describe("names and kinds", () => {
  it("knows .env files", () => {
    for (const p of [".env", "app/.env.local", ".env.production"]) expect(isEnvFile(p)).toBe(true);
    for (const p of ["env", ".envrc", "x.env", "src/.environment"]) expect(isEnvFile(p)).toBe(false);
  });

  it("picks a language by extension or name", () => {
    expect(languageOf("src/app.tsx")).toBe("tsx");
    expect(languageOf("a/b.YML")).toBe("yaml");
    expect(languageOf(".env.local")).toBe("env");
    expect(languageOf("Dockerfile")).toBe("dockerfile");
    expect(languageOf("README")).toBeNull();
    expect(languageOf("photo.png")).toBeNull();
  });

  it("refuses names that leave the session or touch .git", () => {
    expect(nameProblem("src/new.ts")).toBeNull();
    for (const n of ["", "  ", "/etc/x", "../x", "a/../../x", ".git/config", "a//b", "a\nb", "a\\b"])
      expect(nameProblem(n)).not.toBeNull();
  });

  it("lists folders first, then names as people sort them", () => {
    const l = sortEntries([
      { name: "b.ts", size: 1 },
      { name: "src", dir: true, size: 0 },
      { name: "a10.ts", size: 1 },
      { name: "a2.ts", size: 1 },
      { name: "App", dir: true, size: 0 },
    ]);
    expect(l.map((e) => e.name)).toEqual(["App", "src", "a2.ts", "a10.ts", "b.ts"]);
  });
});

describe("conflicts and the draft", () => {
  it("knows git's conflict markers", () => {
    expect(hasMarkers("a\n<<<<<<< Updated upstream\nx\n=======\ny\n>>>>>>> Stashed changes\n")).toBe(true);
    expect(hasMarkers("a <<<<<<< b\n")).toBe(false);
  });

  it("a conflicted file stays conflicted until saved without markers", () => {
    let o = opened({ ...file("<<<<<<< a\nx\n=======\ny\n>>>>>>> b\n"), conflict: true });
    expect(o.conflicted).toBe(true);
    o = openReducer(o, { t: "saved", text: "<<<<<<< a\nx\n", version: "v1" });
    expect(o.conflicted).toBe(true);
    o = openReducer(o, { t: "saved", text: "x and y\n", version: "v2" });
    expect(o.conflicted).toBe(false);
  });

  it("opens .env files from Brine's store, the rest from git", () => {
    expect(opened({ ...file("A=1\n"), outside_git: true }).place).toBe("env");
    expect(opened(file("x")).place).toBe("git");
  });

  it("labels the draft", () => {
    expect(draftLabel(1)).toBe("1 change not sent");
    expect(draftLabel(3)).toBe("3 changes not sent");
  });
});
