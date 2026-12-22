import { COPY_FAILED, type CopyState } from "../lib/clipboard";
import { useCopy } from "../lib/use-copy";
import { Icon } from "./icons";

/** A copy button's icon for its state. */
export function CopyIcon({ state, size = 13 }: { state: CopyState; size?: number }) {
  return <Icon name={state === "copied" ? "check" : state === "failed" ? "warn" : "copy"} size={size} />;
}

/** A copy button's icon and words; "Copied" only when it worked. */
export function CopyLabel({ state, label = "Copy", size }: { state: CopyState; label?: string; size?: number }) {
  return (
    <>
      <CopyIcon state={state} size={size} /> {state === "copied" ? "Copied" : state === "failed" ? "Not copied" : label}
    </>
  );
}

/** The tooltip that explains a failed copy. */
export function copyTitle(state: CopyState, idle = "Copy"): string {
  return state === "failed" ? COPY_FAILED : idle;
}

/** A button that copies text: with words, or only the icon when label is "". */
export function CopyButton({
  text,
  label = "Copy",
  className = "btn",
  size = 14,
  ariaLabel,
}: {
  text: string;
  label?: string;
  className?: string;
  size?: number;
  ariaLabel?: string;
}) {
  const [state, copy] = useCopy();
  return (
    <button
      type="button"
      className={className}
      aria-label={ariaLabel}
      title={copyTitle(state, ariaLabel ?? label)}
      onClick={() => copy(text)}
    >
      {label ? <CopyLabel state={state} label={label} size={size} /> : <CopyIcon state={state} size={size} />}
    </button>
  );
}
