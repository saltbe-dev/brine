// The audits of the Gunter tab: a project's grade, its problems and what was
// checked, on the page and as a file. The report is untrusted: plain text.
import { useState } from "react";
import { cn } from "../brand";
import {
  findingPlace,
  isSeverity,
  SEVERITIES,
  severityLabel,
  type AuditReport,
  type ReportFinding,
  type Severity,
} from "../lib/gunter-report";
import { ago } from "../lib/sessions";
import { Icon } from "./icons";

const GRADE: Record<string, string> = {
  A: "Only small things, or nothing, to fix.",
  B: "Some problems of medium severity.",
  C: "A serious problem, or many medium ones.",
  D: "A few serious problems.",
  F: "Critical or many serious problems. Start with these.",
};

export function ReportView({ r }: { r: AuditReport }) {
  const [only, setOnly] = useState<Severity | null>(null);
  const all = r.findings ?? [];
  const list = only ? all.filter((f) => f.severity === only) : all;
  return (
    <div className="flex flex-col gap-4">
      <section className="card flex flex-wrap items-center gap-4 p-4" aria-label="Grade">
        <span className={cn("gunter-grade", `g-${/^[A-F]$/.test(r.grade ?? "") ? r.grade : "none"}`)}>
          {r.grade ?? "?"}
        </span>
        <div className="min-w-[180px] flex-1">
          <p className="h3 text-[15px]">{r.name}</p>
          <p className="sub mt-0.5">{GRADE[r.grade ?? ""]}</p>
          <p className="t4 mt-1 text-[11.5px]">
            {r.generated ? <span>{ago(r.generated)}</span> : null}
            {r.commit ? <span className="font-mono"> · {r.commit.slice(0, 8)}</span> : null}
          </p>
        </div>
        <div className="flex flex-wrap gap-1.5" role="group" aria-label="Show one severity">
          {SEVERITIES.map((s) => (
            <button
              key={s}
              type="button"
              className={cn("gunter-count", `s-${s}`)}
              aria-pressed={only === s}
              disabled={!r.counts?.[s]}
              onClick={() => setOnly(only === s ? null : s)}
            >
              <b>{r.counts?.[s] ?? 0}</b>
              <span>{severityLabel(s)}</span>
            </button>
          ))}
        </div>
      </section>

      {all.length === 0 ? (
        <section className="card flex items-center gap-3 p-4" aria-label="Problems">
          <Icon name="check" size={18} className="c-green shrink-0" />
          <p className="text-[13px]">No open problems in what was checked.</p>
        </section>
      ) : (
        <ul className="flex flex-col gap-2" aria-label="Problems">
          {list.map((f) => (
            <FindingItem key={f.id} f={f} />
          ))}
        </ul>
      )}

      {r.checklist?.length ? (
        <details className="card gunter-fold p-4">
          <summary>
            <span className="h3 flex-1 text-[14px]">What was checked</span>
            <Icon name="chev-d" size={15} />
          </summary>
          <ul className="mt-3 grid gap-x-6 gap-y-2 md:grid-cols-2">
            {r.checklist.map((c) => (
              <li key={c.id} className="text-[12.5px]">
                <span className="t4 font-mono text-[11px]">{c.id}</span> {c.title}
                <p className="t4 text-[11.5px]">{c.coverage}</p>
              </li>
            ))}
          </ul>
        </details>
      ) : null}
      {r.notes?.length ? (
        <section className="card p-4" aria-label="Notes">
          <p className="label">Notes</p>
          {r.notes.map((n, i) => (
            <p key={i} className="sub mt-1.5">
              {n}
            </p>
          ))}
        </section>
      ) : null}
    </div>
  );
}

function FindingItem({ f }: { f: ReportFinding }) {
  const place = findingPlace(f);
  return (
    <li>
      <details className="card gunter-fold p-3.5">
        <summary>
          <span className={cn("gunter-sev", `s-${isSeverity(f.severity) ? f.severity : "info"}`)}>
            {severityLabel(f.severity)}
          </span>
          <span className="min-w-0 flex-1">
            <span className="block text-[13px] font-medium">{f.title}</span>
            {place ? <span className="t4 block font-mono text-[11px] break-all">{place}</span> : null}
          </span>
          <Icon name="chev-d" size={15} />
        </summary>
        <div className="mt-3 flex flex-col gap-3 text-[13px] leading-relaxed text-[var(--t2)]">
          {f.needs_review ? <p className="c-wait text-[12px]">Gunter is not sure: look before you change it.</p> : null}
          {f.what ? <p>{f.what}</p> : null}
          {f.why ? (
            <div>
              <p className="label">Why it matters</p>
              <p className="mt-1">{f.why}</p>
            </div>
          ) : null}
          {f.evidence ? (
            <div>
              <p className="label">Evidence</p>
              <pre className="gunter-code">{f.evidence}</pre>
            </div>
          ) : null}
          {f.fix ? (
            <div>
              <p className="label">How to fix</p>
              <pre className="gunter-code">{f.fix}</pre>
            </div>
          ) : null}
        </div>
      </details>
    </li>
  );
}
