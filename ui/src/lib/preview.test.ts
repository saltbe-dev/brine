import { describe, expect, it } from "vitest";
import {
  buildPickPrompt,
  choosePort,
  FRAME_SANDBOX,
  pickCommand,
  pickSummary,
  previewMessage,
  readFrameMessage,
  readPickMessage,
  stateOf,
  type PickMessage,
  type PreviewState,
} from "./preview";

describe("preview", () => {
  it("keeps the chosen port while it listens, else picks a likely dev server", () => {
    const ports = [{ port: 8080 }, { port: 5173 }, { port: 9229 }];
    expect(choosePort([], 5173)).toBeUndefined();
    expect(choosePort(ports, 8080)).toBe(8080);
    expect(choosePort(ports, 1234)).toBe(5173);
    expect(choosePort([{ port: 9229 }, { port: 7000 }])).toBe(7000);
  });

  it("reads messages from the frame's own origin only", () => {
    const frame = "http://127.0.0.1:7440/__brine/enter?t=x";
    const msg = { brinePreview: { state: "no-server", port: 5173 } };
    expect(readFrameMessage({ origin: "http://127.0.0.1:7440", data: msg }, frame)).toEqual({
      state: "no-server",
      port: 5173,
    });
    for (const origin of ["http://127.0.0.1:7441", "http://127.0.0.1:7433", "null", "https://127.0.0.1:7440"])
      expect(readFrameMessage({ origin, data: msg }, frame)).toBeNull();
    expect(readFrameMessage({ origin: "http://127.0.0.1:7440", data: msg }, null)).toBeNull();
    for (const data of [null, "x", { brinePreview: "x" }, { brinePreview: { state: "<script>" } }, {}])
      expect(readFrameMessage({ origin: "http://127.0.0.1:7440", data }, frame)).toBeNull();
  });

  it("has a message for every state, and retries only what clears up", () => {
    const states: PreviewState[] = [
      "no-server",
      "port-closed",
      "starting",
      "session-off",
      "creating",
      "restarting",
      "lost",
      "old-image",
      "busy",
      "expired",
      "frame-refused",
      "no-preview-port",
      "view-only",
      "unavailable",
      "cloudflare",
    ];
    for (const s of states) expect(previewMessage(s, 5173).text.length).toBeGreaterThan(20);
    expect(previewMessage("port-closed", 5173).text).toContain("5173");
    for (const s of ["old-image", "view-only", "cloudflare", "unavailable", "frame-refused"] as const)
      expect(previewMessage(s).retry).toBe(false);
    for (const s of ["no-server", "starting", "restarting", "lost", "session-off", "no-preview-port"] as const)
      expect(previewMessage(s).retry).toBe(true);
    expect(previewMessage("cloudflare").text).toContain("Cloudflare Tunnel");
    expect(previewMessage("old-image").text).toContain("new session");
  });

  it("sandboxes the frame without letting it navigate the page or escape", () => {
    expect(FRAME_SANDBOX).toContain("allow-scripts");
    expect(FRAME_SANDBOX).not.toContain("top-navigation");
    expect(FRAME_SANDBOX).not.toContain("escape-sandbox");
  });

  it("reads a state from an API error", () => {
    expect(stateOf({ error: "x", state: "no-preview-port" })).toBe("no-preview-port");
    expect(stateOf(undefined)).toBeUndefined();
  });
});

describe("preview select mode", () => {
  const frameURL = "http://127.0.0.1:7440/__brine/enter?t=x";
  const origin = "http://127.0.0.1:7440";
  const frame = { name: "frame window" };
  const button = {
    tag: "button",
    classes: ["btn", "primary"],
    text: "Buy now",
    selector: "main > section.pricing > div:nth-of-type(2) > button",
    html: '<button class="btn primary" data-testid="buy">Buy now</button>',
    attrs: { "data-testid": "buy", onclick: "steal()" },
    box: { x: 310.4, y: 820, w: 120, h: 40 },
    style: { color: "rgb(255,255,255)", "background-color": "rgb(37,99,235)", "font-size": "16px", "font-weight": "600", cursor: "x" }, // prettier-ignore
    component: { framework: "react", name: "PricingCard", file: "src/components/PricingCard.tsx:42" },
  };
  const read = (data: unknown, o = origin, source: unknown = frame) =>
    readPickMessage({ origin: o, data, source }, frameURL, frame);

  it("reads the selector's messages from the frame only", () => {
    expect(read({ brinePick: { kind: "ready" } })).toEqual({ kind: "ready" });
    expect(read({ brinePick: { kind: "cancel" } })).toEqual({ kind: "cancel" });
    expect(read({ brinePick: { kind: "applied", el: { tag: "li" } } })).toEqual({ kind: "applied" });
    expect(read({ brinePick: { kind: "page", page: "/login?x=1" } })).toEqual({ kind: "page", page: "/login?x=1" });
    expect(read({ brinePick: { kind: "page", page: "//evil.test" } })).toEqual({ kind: "page", page: "/" });
    for (const o of ["http://127.0.0.1:7441", "http://127.0.0.1:7433", "null"])
      expect(read({ brinePick: { kind: "ready" } }, o)).toBeNull();
    // Another window of the same origin (a popup of the site, a nested frame).
    expect(read({ brinePick: { kind: "ready" } }, origin, {})).toBeNull();
    expect(readPickMessage({ origin, data: { brinePick: { kind: "ready" } } }, null)).toBeNull();
    for (const data of [null, "x", {}, { brinePick: "on" }, { brinePick: { kind: "run" } }, { brinePick: [] }])
      expect(read(data)).toBeNull();
  });

  it("keeps only known fields of an element, cut to size", () => {
    const m = read({ brinePick: { kind: "select", el: button, page: "/pricing?x=1#top", extra: 1 } });
    expect(m).toEqual({
      kind: "select",
      page: "/pricing?x=1#top",
      el: {
        ...button,
        attrs: { "data-testid": "buy" },
        box: { x: 310, y: 820, w: 120, h: 40 },
        style: { color: "rgb(255,255,255)", "background-color": "rgb(37,99,235)", "font-size": "16px", "font-weight": "600" }, // prettier-ignore
      },
    });
    const long = read({
      brinePick: {
        kind: "select",
        page: "https://evil.example/",
        el: {
          tag: "div",
          text: "a".repeat(5000),
          html: "<div>\u001b[201~\u0007" + "b".repeat(5000),
          classes: Array.from({ length: 50 }, (_, i) => `c${i}`),
          component: { framework: "<script>", name: "N".repeat(500) },
          box: { x: "1", y: 0, w: 0, h: 0 },
        },
      },
    });
    if (long?.kind !== "select") throw new Error("not read");
    expect(long.page).toBe("/");
    expect(long.el.text!.length).toBe(80);
    expect(long.el.html!.length).toBe(300);
    expect([...long.el.html!].some((c) => c.charCodeAt(0) < 32)).toBe(false);
    expect(long.el.classes).toHaveLength(6);
    expect(long.el.component).toEqual({ name: "N".repeat(79) + "…" });
    expect(long.el.box).toBeUndefined();
    for (const tag of ["", "BUTTON", "<img>", 3, "a".repeat(60)])
      expect(read({ brinePick: { kind: "select", el: { tag }, page: "/" } })).toBeNull();
  });

  it("reads a move only with both elements and a known place", () => {
    const move = { kind: "move", el: { tag: "li", text: "Two" }, target: { tag: "li", text: "One" }, page: "/" };
    expect(read({ brinePick: { ...move, where: "before" } })).toEqual({ ...move, where: "before" });
    expect(read({ brinePick: { ...move, where: "inside" } })?.kind).toBe("move");
    expect(read({ brinePick: { ...move, where: "over" } })).toBeNull();
    expect(read({ brinePick: { ...move, where: "after", target: undefined } })).toBeNull();
  });

  it("names commands and elements in a few words", () => {
    expect(pickCommand("on")).toEqual({ brinePick: { cmd: "on" } });
    expect(pickCommand("sent")).toEqual({ brinePick: { cmd: "sent" } });
    expect(pickSummary({ tag: "button", classes: ["btn"], text: "Buy now" })).toBe("button.btn · Buy now");
    expect(pickSummary({ tag: "a", id: "home" })).toBe("a#home");
    expect(pickSummary({ tag: "img", attrs: { alt: "Logo" } })).toBe("img · Logo");
  });

  it("writes the request for the agent", () => {
    const m = read({ brinePick: { kind: "select", el: button, page: "/pricing" } }) as Extract<PickMessage, { kind: "select" }>; // prettier-ignore
    expect(buildPickPrompt(m, "  make it green and larger\n", 5173)).toBe(
      [
        "In the preview (http://localhost:5173/pricing) I selected this element:",
        '  <button class="btn primary" data-testid="buy">Buy now</button>',
        "  selector: main > section.pricing > div:nth-of-type(2) > button",
        "  component: PricingCard (src/components/PricingCard.tsx:42)",
        "  120×40 at (310, 820) · color rgb(255,255,255) on rgb(37,99,235) · 16px/600",
        "Change: make it green and larger",
      ].join("\n"),
    );
    const move: PickMessage = {
      kind: "move",
      el: { tag: "li", html: "<li>Two</li>", selector: "ul > li:nth-of-type(2)" },
      target: { tag: "li", html: "<li>One</li>", style: { color: "rgb(0, 0, 0)", "background-color": "rgba(0, 0, 0, 0)" } }, // prettier-ignore
      where: "before",
      page: "/",
    };
    expect(buildPickPrompt(move, "", 3000)).toBe(
      [
        "In the preview (http://localhost:3000/) I dragged an element to a new place. Move this element:",
        "  <li>Two</li>",
        "  selector: ul > li:nth-of-type(2)",
        "to before this one:",
        "  <li>One</li>",
        "  color rgb(0, 0, 0)",
        "Change the source code so the page renders in this order.",
      ].join("\n"),
    );
    expect(buildPickPrompt({ ...move, where: "inside" }, "keep the gap", 3000)).toContain(
      "to inside this one (as its last child):",
    );
    expect(buildPickPrompt({ ...move, where: "inside" }, "keep the gap", 3000)).toMatch(/\nNotes: keep the gap$/);
  });
});
