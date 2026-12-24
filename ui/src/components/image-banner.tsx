import { useEffect, useState } from "react";
import { api } from "../lib/api";
import { Icon } from "./icons";

/**
 * Tells the person when the session image is not on this computer: sessions,
 * sign-ins and Gunter cannot start without it. Checks again every 20 seconds
 * until it is there (Brine may be pulling it), then goes away.
 */
export function ImageBanner() {
  const [image, setImage] = useState<string | null>(null);
  const [hidden, setHidden] = useState(false);
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const check = (): void => {
      void api
        .settings()
        .then((s) => {
          if (!live) return;
          const missing = s.image && !s.image.ready ? s.image.name : null;
          setImage(missing);
          if (missing) timer = setTimeout(check, 20_000);
        })
        .catch(() => {
          if (live) timer = setTimeout(check, 60_000);
        });
    };
    check();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, []);
  if (!image || hidden) return null;
  return (
    <div
      className="pb-safe pointer-events-none fixed inset-x-0 bottom-0 z-[70] flex justify-center px-4"
      role="alert"
      data-testid="image-banner"
    >
      <div className="pop pointer-events-auto mb-3 flex max-w-xl items-start gap-3 px-4 py-3 text-[13px] text-[var(--t1)]">
        <p className="min-w-0 flex-1">
          The session image <code className="mono">{image}</code> isn't ready, so sessions, sign-ins and Gunter cannot
          start. Run <code className="mono">brine doctor</code> on the computer running Brine.
        </p>
        <button type="button" className="btn ghost sm" onClick={() => setHidden(true)} aria-label="Close">
          <Icon name="x" size={14} />
        </button>
      </div>
    </div>
  );
}
