// Brine's preview selector (internal/preview/pick.go). Loaded into the site's
// pages in the UI's frame, it does nothing until the UI sends "on": then a
// click selects an element and a drag moves one, and what was picked goes to
// the UI, which asks the person what to change. It answers only the frame's
// parent (frame-ancestors makes that Brine's UI).
//
// It never changes the site's own elements: the page belongs to its framework
// (React, Vue, Svelte…), which would reconcile against a DOM it did not make
// and show the wrong thing after the next update. A move is shown in an
// overlay of its own instead: a copy of the element where it would go, the
// original dimmed in place. Sent, the copy goes away and the page stays as
// its code says until the agent changes the code.
(function () {
  "use strict";
  var me = document.currentScript;
  if (me && me.parentNode) me.parentNode.removeChild(me); // out of the way of hydration
  var win = window;
  if (win.parent === win) return;
  try {
    if (win.__brinePick) return;
    Object.defineProperty(win, "__brinePick", { value: true });
  } catch (e) {
    return;
  }

  var MAX = 2147483647;
  var DRAG_PX = 6;
  var HOLD_MS = 350;
  var TOUCH_SLOP = 10;
  var GHOST_NODES = 150; // a larger element is shown as a plain box
  var VOID =
    /^(area|base|br|col|embed|hr|img|input|link|meta|source|track|wbr|textarea|select|svg|video|audio|canvas|iframe)$/;
  var ATTRS = ["href", "src", "alt", "aria-label", "role", "data-testid", "name", "type", "placeholder"];
  var STYLES = ["color", "background-color", "font-size", "font-weight", "padding", "margin", "border-radius", "display", "gap"]; // prettier-ignore

  var on = false;
  var uiOrigin = null;
  var host, ui; // overlay: a shadow root of our own
  var hover = null;
  var selected = null; // {el, sel}: sel finds it again after the framework replaces it
  var press = null; // {x, y, el, touch, armed, dragging, timer, ghost}
  var drop = null; // {target, where, side}
  var justDragged = false;
  var pending = null; // a move not sent yet: {el, sel, target, tsel, where, side, ghost, stale}
  var waiting = null; // a move sent: {el, parent, places, was}, until the page changes there
  var point = null; // the pointer's last place, to find what is under it after a change
  var observer = null; // MutationObserver: the page changed
  var sizes = null; // ResizeObserver: what is drawn changed size
  var sized = [];
  var frame = 0; // a redraw is scheduled

  function send(m) {
    if (!uiOrigin) return;
    try {
      win.parent.postMessage({ brinePick: m }, uiOrigin);
    } catch (e) {
      /* the parent went away */
    }
  }

  win.addEventListener("message", function (e) {
    if (e.source !== win.parent || !e.data || typeof e.data !== "object") return;
    var c = e.data.brinePick;
    if (!c || typeof c !== "object" || typeof c.cmd !== "string") return;
    uiOrigin = e.origin;
    if (c.cmd === "on") {
      start();
      send({ kind: "ready" });
    } else if (c.cmd === "off") stop();
    else if (c.cmd === "clear") clearSelection();
    else if (c.cmd === "undo") undo();
    else if (c.cmd === "sent") sent();
    else if (c.cmd === "page") send({ kind: "page", page: page() }); // where the page is, Select off or on
  });

  // --- turning on and off

  var listeners = [
    ["pointermove", onMove, { capture: true, passive: true }],
    ["pointerdown", onDown, true],
    ["pointerup", onUp, true],
    ["pointercancel", cancelPress, true],
    ["mousedown", block, true],
    ["mouseup", block, true],
    ["click", onClick, true],
    ["dblclick", block, true],
    ["auxclick", block, true],
    ["contextmenu", block, true],
    ["submit", block, true],
    ["dragstart", block, true],
    ["touchstart", onTouchStart, { capture: true, passive: true }],
    ["touchmove", onTouchMove, { capture: true, passive: false }],
    ["touchend", onTouchEnd, { capture: true, passive: false }],
    ["touchcancel", cancelPress, true],
    ["keydown", onKey, true],
    ["scroll", later, { capture: true, passive: true }],
    ["resize", later, { passive: true }],
    ["transitionend", later, { capture: true, passive: true }],
    ["animationend", later, { capture: true, passive: true }],
    ["load", later, { capture: true, passive: true }], // images and fonts take their size
    ["pagehide", stop, false],
  ];

  function start() {
    if (on) return;
    on = true;
    for (var i = 0; i < listeners.length; i++) win.addEventListener(listeners[i][0], listeners[i][1], listeners[i][2]);
    try {
      observer = new MutationObserver(changed);
      observer.observe(document.documentElement, { childList: true, subtree: true, attributes: true, characterData: true }); // prettier-ignore
    } catch (e) {
      observer = null;
    }
    try {
      sizes = new ResizeObserver(later);
    } catch (e) {
      sizes = null;
    }
    draw();
  }

  function stop() {
    if (!on) return;
    on = false;
    for (var i = 0; i < listeners.length; i++)
      win.removeEventListener(listeners[i][0], listeners[i][1], listeners[i][2]);
    if (observer) observer.disconnect();
    if (sizes) sizes.disconnect();
    observer = sizes = null;
    sized = [];
    if (frame) cancelAnimationFrame(frame);
    frame = 0;
    cancelPress();
    hover = selected = drop = pending = waiting = point = null;
    if (host && host.parentNode) host.parentNode.removeChild(host);
  }

  function clearSelection() {
    selected = drop = pending = null;
    cancelPress();
    draw();
  }

  // undo: the move shown is dropped. The page itself was never changed.
  function undo() {
    pending = null;
    selected = null;
    draw();
  }

  // sent: the move went to the agent. The copy goes, the page shows what its
  // code says, and "applied" goes to the UI when the page changes around the
  // element (the agent's edit reached it).
  function sent() {
    var p = pending;
    clearSelection();
    waiting = null;
    if (!p) return;
    var el = alive(p.el, p.sel);
    if (!el) return;
    var t = alive(p.target, p.tsel);
    var places = [el.parentNode];
    if (t && t.parentNode !== el.parentNode && p.where !== "inside") places.push(t.parentNode);
    if (t && p.where === "inside") places.push(t);
    waiting = { el: el, parent: el.parentNode, places: places, was: signature(places) };
  }

  // --- following the page as it changes (an update of the dev server, a
  // state change, a font that loads)

  function changed(records) {
    if (pending && pending.el && !pending.stale) {
      for (var i = 0; i < records.length; i++) {
        if (pending.el.contains(records[i].target)) {
          pending.stale = true; // the copy no longer looks like it
          break;
        }
      }
    }
    later();
  }

  function later() {
    if (!on || frame) return;
    frame = requestAnimationFrame(function () {
      frame = 0;
      refresh();
    });
  }

  // refresh: what is drawn follows the page. An element the framework
  // replaced is found again where it can be; what is under the pointer is
  // looked up again.
  function refresh() {
    if (!on) return;
    if (waiting) {
      var w = waiting;
      if (!w.el.isConnected || w.el.parentNode !== w.parent || signature(w.places) !== w.was) {
        waiting = null;
        send({ kind: "applied" });
      }
    }
    if (selected) {
      var s = alive(selected.el, selected.sel);
      if (s) selected.el = s;
      else selected = null;
    }
    if (pending) {
      var el = alive(pending.el, pending.sel);
      var t = alive(pending.target, pending.tsel);
      if (el !== pending.el) pending.stale = true;
      pending.el = el;
      pending.target = t;
      if (el && pending.stale) {
        pending.ghost = ghostOf(el);
        pending.stale = false;
      }
    }
    if (drop && !drop.target.isConnected) drop = null;
    if (!press && point) hover = at(point.x, point.y);
    else if (hover && !hover.isConnected) hover = null;
    draw();
  }

  // signature: what the children of the places look like. A framework may
  // apply a new order by moving elements or by rewriting them where they are
  // (React without keys does that), so it is their content that tells.
  function signature(places) {
    var s = "";
    for (var i = 0; i < places.length; i++) {
      var p = places[i];
      if (!p || !p.isConnected) return "gone" + i;
      for (var c = p.firstElementChild; c; c = c.nextElementSibling)
        s += "<" + c.tagName + ">" + cut(c.textContent, 200) + (c.getAttribute("href") || "") + "\u0000";
      s += "\u0001";
    }
    return s;
  }

  // alive: el if it is still in the page, else what sel finds now (the same
  // kind of element), else null.
  function alive(el, sel) {
    if (!el) return null;
    if (el.isConnected) return el;
    if (!sel) return null;
    try {
      var n = document.querySelector(sel);
      return n && n.tagName === el.tagName && pickable(n) ? n : null;
    } catch (e) {
      return null;
    }
  }

  // --- events

  function block(e) {
    e.preventDefault();
    e.stopPropagation();
    e.stopImmediatePropagation();
  }

  function pickable(el) {
    if (!el || el.nodeType !== 1 || el === document.documentElement || el === host) return null;
    return el;
  }

  function at(x, y) {
    return pickable(document.elementFromPoint(x, y));
  }

  function onMove(e) {
    if (e.pointerType === "touch") return; // touch has its own events
    point = { x: e.clientX, y: e.clientY };
    if (press && !press.touch) {
      if (!press.dragging && dist(press, e) > DRAG_PX) startDrag(press);
      if (press.dragging) {
        drop = dropAt(e.clientX, e.clientY, press.el);
        hover = null;
        draw();
        return;
      }
    }
    var el = at(e.clientX, e.clientY);
    if (el !== hover) {
      hover = el;
      draw();
    }
  }

  function onDown(e) {
    block(e);
    justDragged = false;
    if (e.pointerType === "touch" || e.button !== 0 || !e.isPrimary) return;
    var el = at(e.clientX, e.clientY);
    if (el) press = { x: e.clientX, y: e.clientY, el: el, touch: false, dragging: false };
  }

  function onUp(e) {
    block(e);
    if (e.pointerType === "touch") return;
    if (press && press.dragging) {
      finishDrag();
      justDragged = true;
    }
    press = null;
  }

  function onClick(e) {
    block(e);
    if (justDragged) {
      justDragged = false;
      return;
    }
    var el = pickable(e.target) || at(e.clientX, e.clientY);
    if (el) choose(el);
  }

  function onTouchStart(e) {
    cancelPress();
    if (e.touches.length !== 1) return;
    var t = e.touches[0];
    var el = at(t.clientX, t.clientY);
    if (!el) return;
    var p = { x: t.clientX, y: t.clientY, el: el, touch: true, armed: false, dragging: false };
    p.timer = setTimeout(function () {
      if (press !== p) return;
      p.armed = true;
      selected = { el: el, sel: "" };
      hover = null;
      draw();
    }, HOLD_MS);
    press = p;
  }

  function onTouchMove(e) {
    if (!press || !press.touch) return;
    var t = e.touches[0];
    if (!t) return;
    if (!press.armed) {
      // Moving before the hold: the page scrolls as usual.
      if (dist(press, t) > TOUCH_SLOP) cancelPress();
      return;
    }
    e.preventDefault();
    if (!press.dragging && dist(press, t) > DRAG_PX) startDrag(press);
    if (press.dragging) {
      drop = dropAt(t.clientX, t.clientY, press.el);
      draw();
    }
  }

  function onTouchEnd(e) {
    if (!press || !press.touch) return;
    var p = press;
    if (p.timer) clearTimeout(p.timer);
    if (!p.armed) {
      press = null; // a tap: the click that follows selects
      return;
    }
    e.preventDefault(); // no click after a hold
    if (p.dragging) finishDrag();
    else choose(p.el);
    press = null;
  }

  function cancelPress() {
    if (press && press.timer) clearTimeout(press.timer);
    press = null;
    if (drop) {
      drop = null;
      draw();
    }
  }

  function onKey(e) {
    if (e.key !== "Escape") return;
    block(e);
    if (press) {
      cancelPress();
      return;
    }
    selected = drop = pending = null;
    draw();
    send({ kind: "cancel" });
  }

  function dist(a, b) {
    return Math.abs(a.x - b.clientX) + Math.abs(a.y - b.clientY);
  }

  // --- selecting and moving

  function choose(el) {
    var d = describe(el);
    pending = null; // one pick at a time: the panel shows only the last
    selected = { el: el, sel: d.selector || "" };
    draw();
    send({ kind: "select", el: d, page: page() });
  }

  function startDrag(p) {
    p.dragging = true;
    pending = null;
    selected = { el: p.el, sel: "" };
    p.ghost = ghostOf(p.el);
  }

  function finishDrag() {
    var d = drop;
    var el = press.el;
    drop = null;
    if (!d) {
      draw();
      return;
    }
    // Described where they are: the page is as the source says.
    var a = describe(el);
    var b = describe(d.target);
    var msg = { kind: "move", el: a, target: b, where: d.where, page: page() };
    pending = {
      el: el,
      sel: a.selector || "",
      target: d.target,
      tsel: b.selector || "",
      where: d.where,
      side: d.side,
      ghost: press.ghost || ghostOf(el),
      stale: false,
    };
    selected = { el: el, sel: a.selector || "" };
    draw();
    send(msg);
  }

  // dropAt: where the dragged element would go for a pointer at x, y.
  function dropAt(x, y, dragged) {
    var t = at(x, y);
    if (!t || t === document.body || dragged.contains(t)) return null;
    if (emptyContainer(t)) return { target: t, where: "inside" };
    if (!t.parentNode || t.parentNode === document) return null;
    var r = t.getBoundingClientRect();
    var side = sideways(t);
    var before = side ? x < r.left + r.width / 2 : y < r.top + r.height / 2;
    return { target: t, where: before ? "before" : "after", side: side };
  }

  function emptyContainer(el) {
    if (VOID.test(el.tagName.toLowerCase()) || el.children.length) return false;
    return !(el.textContent || "").trim();
  }

  // sideways: siblings of el sit left and right of each other.
  function sideways(el) {
    try {
      if (/^inline/.test(getComputedStyle(el).display)) return true;
      var ps = getComputedStyle(el.parentNode);
      if (/flex$/.test(ps.display)) return !/column/.test(ps.flexDirection);
      if (/grid$/.test(ps.display)) return true;
    } catch (e) {
      /* not an element with a style */
    }
    return false;
  }

  // --- describing an element for the agent

  function cut(s, n) {
    s = String(s == null ? "" : s)
      .replace(/\s+/g, " ")
      .trim();
    return s.length > n ? s.slice(0, n - 1) + "…" : s;
  }

  function tagOf(el) {
    return el.tagName.toLowerCase();
  }

  function describe(el) {
    var d = { tag: tagOf(el) };
    try {
      if (el.id) d.id = cut(el.id, 100);
      var cl = [];
      for (var i = 0; i < el.classList.length && cl.length < 6; i++) cl.push(cut(el.classList[i], 60));
      if (cl.length) d.classes = cl;
      var text = cut(el.innerText != null ? el.innerText : el.textContent, 80);
      if (text) d.text = text;
      d.selector = selector(el);
      d.html = opening(el, text);
      var attrs = {};
      var any = false;
      for (var j = 0; j < ATTRS.length; j++) {
        var v = el.getAttribute(ATTRS[j]);
        if (v != null) {
          attrs[ATTRS[j]] = cut(v, 200);
          any = true;
        }
      }
      if (any) d.attrs = attrs;
      var r = el.getBoundingClientRect();
      d.box = {
        x: Math.round(r.left + win.scrollX),
        y: Math.round(r.top + win.scrollY),
        w: Math.round(r.width),
        h: Math.round(r.height),
      };
      var cs = getComputedStyle(el);
      var st = {};
      for (var k = 0; k < STYLES.length; k++) st[STYLES[k]] = cut(cs.getPropertyValue(STYLES[k]), 80);
      d.style = st;
    } catch (e) {
      /* keep what we have */
    }
    try {
      var c = component(el);
      if (c) d.component = c;
    } catch (e) {
      /* no framework info */
    }
    return d;
  }

  function esc(s) {
    return win.CSS && CSS.escape ? CSS.escape(s) : String(s).replace(/[^\w-]/g, "\\$&");
  }

  function selector(el) {
    var parts = [];
    for (
      var n = el;
      n && n.nodeType === 1 && n !== document.body && n !== document.documentElement;
      n = n.parentElement
    ) {
      if (n.id) {
        parts.unshift("#" + esc(n.id));
        break;
      }
      var part = tagOf(n);
      var first = n.classList && n.classList[0];
      if (first && first.length <= 30) part += "." + esc(first);
      var p = n.parentElement;
      if (p) {
        var same = 0;
        var index = 0;
        for (var c = p.firstElementChild; c; c = c.nextElementSibling) {
          if (c.tagName === n.tagName) {
            same++;
            if (c === n) index = same;
          }
        }
        if (same > 1) part += ":nth-of-type(" + index + ")";
      }
      parts.unshift(part);
      if (parts.length >= 5) break;
    }
    return cut(parts.join(" > "), 300);
  }

  function opening(el, text) {
    var tag = tagOf(el);
    var s = "<" + tag;
    for (var i = 0; i < el.attributes.length; i++) {
      var a = el.attributes[i];
      if (a.name === "style" && a.value.length > 80) continue;
      s += a.value === "" ? " " + a.name : " " + a.name + '="' + cut(a.value, 80).replace(/"/g, "&quot;") + '"';
    }
    s += ">";
    if (!VOID.test(tag) || tag === "textarea" || tag === "select") s += cut(text, 60) + "</" + tag + ">";
    return cut(s, 300);
  }

  function component(el) {
    var c = {};
    // React: the fiber on the element, then up to the nearest component.
    var key = null;
    for (var k in el) {
      if (k.indexOf("__reactFiber$") === 0 || k.indexOf("__reactInternalInstance$") === 0) {
        key = k;
        break;
      }
    }
    if (key) {
      var f = el[key];
      var src = f && f._debugSource;
      for (var i = 0; f && i < 60; i++, f = f.return) {
        var name = typeName(f.type);
        if (name) {
          c.name = cut(name, 80);
          src = src || f._debugSource;
          break;
        }
      }
      if (src && src.fileName) c.file = cut(src.fileName, 200) + (src.lineNumber ? ":" + src.lineNumber : "");
      if (c.name || c.file) {
        c.framework = "react";
        return c;
      }
    }
    // Vue 3 and 2, on the element or the nearest above it.
    for (var n = el; n && n.nodeType === 1; n = n.parentElement) {
      var v = n.__vueParentComponent;
      if (v && v.type) {
        c.framework = "vue";
        if (v.type.__name || v.type.name) c.name = cut(v.type.__name || v.type.name, 80);
        if (v.type.__file) c.file = cut(v.type.__file, 200);
        return c;
      }
      if (n.__vue__ && n.__vue__.$options) {
        c.framework = "vue";
        if (n.__vue__.$options.name) c.name = cut(n.__vue__.$options.name, 80);
        if (n.__vue__.$options.__file) c.file = cut(n.__vue__.$options.__file, 200);
        return c;
      }
      var sv = n.__svelte_meta;
      if (sv && sv.loc) {
        c.framework = "svelte";
        if (sv.loc.file) c.file = cut(sv.loc.file, 200) + (sv.loc.line != null ? ":" + (sv.loc.line + 1) : "");
        return c;
      }
    }
    return null;
  }

  function typeName(t) {
    if (!t || typeof t === "string") return "";
    if (typeof t === "function") return t.displayName || t.name || "";
    if (typeof t === "object") return t.displayName || typeName(t.render) || typeName(t.type) || "";
    return "";
  }

  function page() {
    return cut(location.pathname + location.search + location.hash, 500);
  }

  // --- the copy of a moved element
  //
  // Built in our own shadow root, so it never touches the page. Its look comes
  // from the computed style of each original element, written inline (the
  // page's style sheets do not reach into the shadow root). Nothing in it runs
  // or loads a page: no scripts, frames or media, no custom elements (whose
  // code would run), no ids, handlers or links.

  var SKIP = /^(script|style|link|meta|base|template|noscript|slot|title)$/;
  var BLANK = /^(iframe|frame|frameset|object|embed|video|audio|canvas|portal|applet|dialog)$/;
  var KEEP = /^(src|srcset|sizes|alt|type|value|placeholder|checked|disabled|selected|width|height|colspan|rowspan|viewbox|d|points|x|y|x1|x2|y1|y2|cx|cy|r|rx|ry|fill|stroke|stroke-width|transform|preserveaspectratio)$/; // prettier-ignore
  var SVG_NS = "http://www.w3.org/2000/svg";

  function ghostOf(el) {
    var left = { n: GHOST_NODES };
    var c = null;
    try {
      c = copy(el, left, true);
    } catch (e) {
      c = null;
    }
    if (c && left.n >= 0) return c;
    // Too large or not copyable: a box with its name.
    var box = document.createElement("div");
    box.textContent = short(el);
    box.style.cssText = "font:600 12px/1.4 ui-monospace,monospace;color:#9f1239;background:rgba(255,255,255,.85);padding:6px 8px;width:100%;height:100%;box-sizing:border-box;overflow:hidden"; // prettier-ignore
    return box;
  }

  function copy(n, left, root) {
    if (n.nodeType === 3) return document.createTextNode(n.nodeValue);
    if (n.nodeType !== 1 || --left.n < 0) return null;
    var tag = n.localName;
    if (SKIP.test(tag)) return null;
    var cs = getComputedStyle(n);
    if (cs.display === "none") return null;
    var svg = n.namespaceURI === SVG_NS;
    if (svg && (tag === "foreignobject" || tag === "foreignObject" || tag === "use" || tag === "a")) return null;
    var c;
    if (svg) c = document.createElementNS(SVG_NS, tag);
    else if (n.namespaceURI !== "http://www.w3.org/1999/xhtml" || BLANK.test(tag) || tag.indexOf("-") >= 0)
      c = document.createElement(/^inline/.test(cs.display) ? "span" : "div");
    else c = document.createElement(tag);
    for (var i = 0; i < n.attributes.length; i++) {
      var a = n.attributes[i];
      if (KEEP.test(a.name.toLowerCase()) && !/^\s*javascript:/i.test(a.value)) {
        try {
          c.setAttribute(a.name, a.value);
        } catch (e) {
          /* not an attribute this element takes */
        }
      }
    }
    if (tag === "input" || tag === "textarea") c.value = n.value;
    var st = c.style;
    for (var j = 0; j < cs.length; j++) st.setProperty(cs[j], cs.getPropertyValue(cs[j]));
    st.setProperty("pointer-events", "none", "important");
    st.setProperty("transition", "none", "important");
    st.setProperty("animation", "none", "important");
    if (root) {
      var r = n.getBoundingClientRect();
      st.setProperty("position", "relative", "important");
      st.setProperty("inset", "auto", "important");
      st.setProperty("margin", "0", "important");
      st.setProperty("transform", "none", "important");
      st.setProperty("float", "none", "important");
      st.setProperty("box-sizing", "border-box", "important");
      st.setProperty("width", r.width + "px", "important");
      st.setProperty("height", r.height + "px", "important");
    }
    if (!BLANK.test(tag) && tag !== "textarea" && tag !== "select") {
      for (var k = n.firstChild; k; k = k.nextSibling) {
        var kc = copy(k, left, false);
        if (left.n < 0) return null;
        if (kc) c.appendChild(kc);
      }
    }
    return c;
  }

  // --- the overlay

  function overlay() {
    if (host && host.isConnected) return ui;
    if (!host) {
      host = document.createElement("brine-pick");
      host.style.cssText =
        "all:initial;position:fixed;inset:0;pointer-events:none;z-index:" + MAX + ";display:block;contain:strict";
      var root = host.attachShadow({ mode: "closed" });
      root.innerHTML =
        "<style>.h,.s,.l,.d,.i,.o,.g{position:fixed;pointer-events:none;box-sizing:border-box;display:none}" +
        ".h{border:2px solid #38bdf8;background:rgba(56,189,248,.08);border-radius:2px}" +
        ".s{border:2px solid #f59e0b;background:rgba(245,158,11,.10);border-radius:2px}" +
        ".l{font:600 11px/16px ui-monospace,monospace;color:#04111f;background:#38bdf8;padding:0 5px;border-radius:3px;white-space:nowrap;max-width:60vw;overflow:hidden;text-overflow:ellipsis}" +
        ".d{background:#f43f5e;border-radius:2px;box-shadow:0 0 0 1px #fff}" +
        ".i{border:2px dashed #f43f5e;background:rgba(244,63,94,.08)}" +
        ".o{background:repeating-linear-gradient(135deg,rgba(255,255,255,.72) 0 6px,rgba(255,255,255,.5) 6px 12px);outline:1px dashed #94a3b8}" +
        ".g{opacity:.9;outline:2px dashed #f43f5e;outline-offset:1px;box-shadow:0 6px 18px rgba(15,23,42,.28);overflow:visible}</style>" +
        '<div class="o"></div><div class="g"></div><div class="h"></div><div class="s"></div><div class="d"></div><div class="l"></div>';
      ui = {
        hover: root.querySelector(".h"),
        sel: root.querySelector(".s"),
        label: root.querySelector(".l"),
        line: root.querySelector(".d"),
        dim: root.querySelector(".o"),
        ghost: root.querySelector(".g"),
        shown: null, // the copy in ghost now
      };
    }
    document.documentElement.appendChild(host);
    return ui;
  }

  function place(div, r) {
    div.style.display = "block";
    div.style.left = r.left + "px";
    div.style.top = r.top + "px";
    div.style.width = r.width + "px";
    div.style.height = r.height + "px";
  }

  function hide(div) {
    div.style.display = "none";
  }

  function short(el) {
    var s = tagOf(el);
    if (el.id) return s + "#" + el.id;
    if (el.classList && el.classList[0]) s += "." + el.classList[0];
    return s;
  }

  // shown: the move drawn now, the one being dragged or the one not sent yet.
  function shownMove() {
    if (press && press.dragging) {
      return drop ? { el: press.el, target: drop.target, where: drop.where, side: drop.side, ghost: press.ghost } : null; // prettier-ignore
    }
    return pending && pending.el && pending.target ? pending : null;
  }

  // ResizeObserver on what is drawn: a size change redraws it.
  function track(els) {
    if (!sizes) return;
    var same = els.length === sized.length;
    for (var i = 0; same && i < els.length; i++) same = els[i] === sized[i];
    if (same) return;
    sizes.disconnect();
    for (var j = 0; j < els.length; j++) sizes.observe(els[j]);
    sized = els;
  }

  function draw() {
    if (!on) return;
    var o = overlay();
    var sel = selected && selected.el.isConnected ? selected.el : null;
    if (hover && !hover.isConnected) hover = null;
    var focus = hover && hover !== sel ? hover : null;
    var dragging = !!(press && press.dragging);
    var mv = shownMove();
    if (mv && !(mv.el.isConnected && mv.target.isConnected)) mv = null;
    track([focus, sel, mv && mv.el, mv && mv.target].filter(Boolean));

    if (sel && !mv) place(o.sel, sel.getBoundingClientRect());
    else hide(o.sel);
    if (focus && !dragging && !mv) place(o.hover, focus.getBoundingClientRect());
    else hide(o.hover);
    var named = focus || sel;
    if (named && !dragging && !mv) {
      var r = named.getBoundingClientRect();
      o.label.textContent = short(named);
      o.label.style.display = "block";
      o.label.style.left = Math.max(0, r.left) + "px";
      o.label.style.top = (r.top > 20 ? r.top - 18 : r.bottom + 2) + "px";
      o.label.style.width = o.label.style.height = "";
    } else hide(o.label);

    var d = mv;
    if (d) {
      var e = d.el.getBoundingClientRect();
      var t = d.target.getBoundingClientRect();
      place(o.dim, e);
      if (d.where === "inside") {
        o.line.className = "i";
        place(o.line, t);
      } else {
        o.line.className = "d";
        var x = d.where === "before" ? t.left : t.right;
        var y = d.where === "before" ? t.top : t.bottom;
        place(o.line, d.side ? { left: x - 2, top: t.top, width: 4, height: t.height } : { left: t.left, top: y - 2, width: t.width, height: 4 }); // prettier-ignore
      }
      // The copy sits on the place it would go: centered on the line, or at
      // the start of an empty container.
      var g = { width: e.width, height: e.height, left: t.left, top: t.top };
      if (d.where !== "inside") {
        if (d.side) {
          g.left = x - e.width / 2;
          g.top = t.top + (t.height - e.height) / 2;
        } else g.top = y - e.height / 2;
      }
      var vw = document.documentElement.clientWidth || win.innerWidth;
      g.left = Math.max(0, Math.min(g.left, vw - g.width));
      g.top = Math.max(0, g.top);
      if (o.shown !== d.ghost) {
        while (o.ghost.firstChild) o.ghost.removeChild(o.ghost.firstChild);
        if (d.ghost) o.ghost.appendChild(d.ghost);
        o.shown = d.ghost;
      }
      place(o.ghost, g);
    } else {
      hide(o.dim);
      hide(o.ghost);
      hide(o.line);
      if (o.shown) {
        while (o.ghost.firstChild) o.ghost.removeChild(o.ghost.firstChild);
        o.shown = null;
      }
    }
  }
})();
