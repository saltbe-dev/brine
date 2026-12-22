import { useCallback, useEffect, useRef, useState } from "react";
import { copyWith, type CopyState } from "./clipboard";

/** A copy button's state and its action. */
export function useCopy(): [CopyState, (text: string) => void] {
  const [state, setState] = useState<CopyState>("idle");
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const copy = useCallback((text: string) => {
    void copyWith(text, (s) => alive.current && setState(s));
  }, []);
  return [state, copy];
}
