// Gunter's mark, and the page that presents it before it is installed.
import { useId, useState } from "react";
import { cn } from "../brand";
import { gunter, type GunterStatus } from "../lib/gunter";
import { formatBytes } from "../lib/sessions";
import { Icon, type IconName } from "./icons";

/** Gunter's mark in color, on its own tile: its penguin with a shield. */
export function GunterLogo({ className }: { className?: string }) {
  const id = useId();
  return (
    <svg viewBox="0 0 512 512" className={className} role="img" aria-label="Gunter">
      <defs>
        <radialGradient id={id} cx="35%" cy="28%" r="85%">
          <stop offset="0" stopColor="#0d2f45" />
          <stop offset="1" stopColor="#030b12" />
        </radialGradient>
        <linearGradient id={`${id}-b`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#8fdcfc" />
          <stop offset="1" stopColor="#38bdf8" />
        </linearGradient>
      </defs>
      <rect width="512" height="512" rx="112.64" fill={`url(#${id})`} />
      <g transform="translate(64 64) scale(16)">
        <ellipse cx="4.6" cy="13.6" rx="3" ry="1.5" transform="rotate(-18 4.6 13.6)" fill="#56c7f7" />
        <path
          d="M6.6 20.6C5.6 20.6 5 19.2 5 16.6v-6C5 6.6 7.6 4 11 4s6 2.6 6 6.6v6c0 2.6-.7 4-2 4z"
          fill={`url(#${id}-b)`}
        />
        <path
          d="M7.4 15.2c1.6-.9 5.4-.9 7 0v2.9c0 1.5-1.5 2-3.5 2s-3.5-.5-3.5-2z"
          fill="#ffffff"
          fillOpacity="0.22"
          stroke="#ffffff"
          strokeOpacity="0.45"
          strokeWidth="0.5"
        />
        <path
          d="M7.8 9.1l2.3.6M14.3 9.1l-2.3.6M9 9.5v1.5M13.1 9.5v1.5"
          stroke="#ffffff"
          strokeWidth="0.95"
          strokeLinecap="round"
        />
        <path d="M10.2 11.5h1.7l-.85 1.1z" fill="#f5b82e" />
        <path
          d="M17.2 9.6l4.4 1.5v3.4c0 2.9-1.9 4.8-4.4 6-2.5-1.2-4.4-3.1-4.4-6v-3.4z"
          fill="#e9f8ff"
          fillOpacity="0.32"
          stroke="#e9f8ff"
          strokeWidth="0.9"
          strokeLinejoin="round"
        />
        <path
          d="M15.6 14.6l1.6 1.4 1.6-1.4"
          fill="none"
          stroke="#ffffff"
          strokeWidth="0.95"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </g>
    </svg>
  );
}

/**
 * The idea in one picture: three calls of a session, one let through, one
 * with its secret masked, one stopped. Drawn, not a screenshot; it plays
 * once, and not at all with reduced motion.
 */
function Scene() {
  return (
    <div className="gunter-show" aria-hidden>
      <div className="gs-row">
        <code>github.list_issues</code>
        <span className="gs-tag ok">Allowed</span>
      </div>
      <div className="gs-row">
        <code>notes.search → key=••••••••</code>
        <span className="gs-tag mask">Secret hidden</span>
      </div>
      <div className="gs-row">
        <code>files.read ~/.ssh/id_ed25519</code>
        <span className="gs-tag no">Blocked</span>
      </div>
    </div>
  );
}

function Benefit({ icon, title, text }: { icon: IconName; title: string; text: string }) {
  return (
    <li className="card flex gap-3 p-3 sm:flex-col sm:gap-1.5 sm:p-3.5">
      <Icon name={icon} size={18} className="mt-0.5 shrink-0 text-[var(--gunter-ink)] sm:mt-0" />
      <div className="min-w-0">
        <p className="h3 text-[13.5px]">{title}</p>
        <p className="sub mt-0.5 text-[12.5px] sm:mt-1.5">{text}</p>
      </div>
    </li>
  );
}

/** How far the download or the install is. */
export function GunterProgress({ job }: { job: NonNullable<GunterStatus["install"]> }) {
  const pct = job.total > 0 ? Math.min(100, Math.round((100 * job.done) / job.total)) : null;
  return (
    <div className="flex flex-col gap-2">
      <p className="text-[13px] text-[var(--t1)]" role="status">
        {job.phase === "install"
          ? "Installing…"
          : job.total > 0
            ? `Downloading… ${formatBytes(job.done)} of ${formatBytes(job.total)}`
            : "Downloading…"}
      </p>
      <div
        className="vicent-bar gunter-bar"
        role="progressbar"
        aria-label="Install progress"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct ?? undefined}
      >
        <i
          style={{ width: `${job.phase === "install" ? 100 : (pct ?? 8)}%` }}
          className={cn(pct === null && job.phase !== "install" && "indef")}
        />
      </div>
    </div>
  );
}

export function GunterIntro({ s, onError }: { s: GunterStatus; onError: (m: string) => void }) {
  const [busy, setBusy] = useState(false);
  const run = (p: () => Promise<unknown>) => {
    setBusy(true);
    p()
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  const job = s.install;
  const running = s.state === "installing";
  const failed = job?.phase === "failed";
  return (
    <div className="gunter-intro mx-auto flex max-w-[720px] flex-col gap-5 pt-4 pb-10 sm:gap-6 lg:pt-8">
      <header className="flex items-center gap-3.5 sm:gap-4">
        <GunterLogo className="size-14 shrink-0 sm:size-[72px]" />
        <div className="min-w-0">
          <h2 className="h1 text-[24px] lg:text-[28px]">Gunter</h2>
          <p className="sub">The security guard of your sessions and your code</p>
        </div>
      </header>

      <Scene />

      {running ? (
        <section className="card flex items-end gap-3 p-4" aria-label="Installing Gunter">
          <div className="min-w-0 flex-1">
            {job ? <GunterProgress job={job} /> : <p className="text-[13px]">Installing…</p>}
          </div>
          {s.can_manage ? (
            <button type="button" className="btn sm" disabled={busy} onClick={() => run(gunter.cancel)}>
              Cancel
            </button>
          ) : null}
        </section>
      ) : (
        <div className="flex flex-col items-start gap-2">
          {failed ? (
            <p className="text-[13px] text-[var(--t2)]" role="alert">
              The install did not finish, and nothing was changed. You can try again.
              {job.error ? <span className="sub mt-1 block font-mono text-[11px]">{job.error}</span> : null}
            </p>
          ) : null}
          {!s.pinned ? (
            <p className="sub">No Gunter release is pinned in this Brine yet, so there is nothing to install.</p>
          ) : !s.can_manage ? (
            <p className="sub">Only this computer or a device with full access can install Gunter.</p>
          ) : (
            <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
              <button type="button" className="btn primary lg" disabled={busy} onClick={() => run(gunter.install)}>
                <Icon name="arrow-up" size={15} className="rotate-180" />
                {failed ? "Try again" : "Install Gunter"}
              </button>
              <p className="sub text-[12px]">{`Version ${s.pinned} · free and open source · remove it anytime`}</p>
            </div>
          )}
        </div>
      )}

      <ul className="grid gap-2 sm:grid-cols-3 sm:gap-2.5" aria-label="What Gunter does">
        <Benefit
          icon="shield"
          title="Guards your tools"
          text="Checks every call to the MCP servers you add, hides secrets, and stops what looks wrong."
        />
        <Benefit
          icon="search"
          title="Audits your code"
          text="Gives each project a grade, with every problem explained and how to fix it."
        />
        <Benefit
          icon="check"
          title="Fixes with you"
          text="Opens a session per serious problem and tests the fix. Nothing is merged without your OK."
        />
      </ul>

      <section className="card p-4" aria-label="What installing does">
        <p className="label">What installing does</p>
        <ul className="vicent-facts mt-2 grid gap-2 text-[13px] text-[var(--t2)]">
          <li>
            <Icon name="lock" size={15} /> Runs in its own container on the computer that runs Brine.
          </li>
          <li>
            <Icon name="folder" size={15} /> Sees only the projects you turn it on for. All start off.
          </li>
          <li>
            <Icon name="cloud" size={15} /> Downloads once from GitHub, and Brine checks the file before it runs.
          </li>
        </ul>
      </section>
    </div>
  );
}
