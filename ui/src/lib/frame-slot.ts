// A frame kept above the pages, at the App's level, so switching tabs hides
// it and coming back shows it as it was, without loading it again: the page
// only marks out its place (the slot), and the frame follows it. Vicent's
// tab and Chip's use it.
import { useLayoutEffect, useState, useSyncExternalStore } from "react";

export interface FrameSlot {
  set: (el: HTMLElement | null) => void;
  use: () => HTMLElement | null;
}

export function frameSlot(): FrameSlot {
  let slot: HTMLElement | null = null;
  const listeners = new Set<() => void>();
  return {
    set(el) {
      slot = el;
      listeners.forEach((l) => l());
    },
    use() {
      return useSyncExternalStore(
        (l) => {
          listeners.add(l);
          return () => listeners.delete(l);
        },
        () => slot,
        () => null,
      );
    },
  };
}

export type Rect = { top: number; left: number; width: number; height: number };

/** The slot's place on the screen, followed as the layout or the phone's keyboard moves it. */
export function useRect(el: HTMLElement | null): Rect | null {
  const [r, setR] = useState<Rect | null>(null);
  useLayoutEffect(() => {
    if (!el) return;
    const on = () => {
      const b = el.getBoundingClientRect();
      setR((p) =>
        p && p.top === b.top && p.left === b.left && p.width === b.width && p.height === b.height
          ? p
          : { top: b.top, left: b.left, width: b.width, height: b.height },
      );
    };
    on();
    const ro = new ResizeObserver(on);
    ro.observe(el);
    window.addEventListener("resize", on);
    window.visualViewport?.addEventListener("resize", on);
    window.visualViewport?.addEventListener("scroll", on);
    return () => {
      ro.disconnect();
      window.removeEventListener("resize", on);
      window.visualViewport?.removeEventListener("resize", on);
      window.visualViewport?.removeEventListener("scroll", on);
    };
  }, [el]);
  return r;
}
