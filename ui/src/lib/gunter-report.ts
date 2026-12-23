// Gunter's audit report (GET /v1/audit/report), as the tab shows it and as
// the file it downloads. All its text is untrusted.
import { t } from "./i18n";

export const SEVERITIES = ["critical", "high", "medium", "low", "info"] as const;
export type Severity = (typeof SEVERITIES)[number];

const LABELS: Record<Severity, string> = {
  critical: t("Critical"),
  high: t("High"),
  medium: t("Medium"),
  low: t("Low"),
  info: t("Info"),
};

export const isSeverity = (s?: string): s is Severity => SEVERITIES.includes(s as Severity);

/** A severity's name on the page; one Gunter adds later shows as it is. */
export const severityLabel = (s?: string): string => (isSeverity(s) ? LABELS[s] : (s ?? ""));

export interface ReportFinding {
  id: string;
  title?: string;
  severity?: string;
  checklist?: string;
  source?: string;
  file?: string;
  line?: number;
  target?: string;
  what?: string;
  why?: string;
  evidence?: string;
  fix?: string;
  needs_review?: boolean;
}

export interface AuditReport {
  name?: string;
  generated?: string;
  commit?: string;
  grade?: string;
  counts?: Record<string, number> | null;
  findings?: ReportFinding[] | null;
  checklist?: { id: string; title: string; coverage: string; open: number }[] | null;
  notes?: string[] | null;
  tools?: string[] | null;
}

/** Where a finding is: file:line, or the address a test called. */
export function findingPlace(f: ReportFinding): string {
  if (f.file) return f.line ? `${f.file}:${f.line}` : f.file;
  return f.target ?? "";
}

const oneLine = (s = "") => s.split(/\s+/).join(" ").trim();

/** A code block whose fence is longer than any run of backticks inside. */
function block(s: string): string {
  const longest = Math.max(2, ...(s.match(/`+/g) ?? []).map((x) => x.length));
  const fence = "`".repeat(longest + 1);
  return [fence, s.trim(), fence].join("\n");
}

/** The report as a Markdown file; what Gunter wrote stays as it is. */
export function reportMarkdown(r: AuditReport): string {
  const item = (label: string, text: string) => `- **${label}:** ${oneLine(text)}`;
  const out = [`# ${t("Gunter security report")}: ${oneLine(r.name)}`, "", `**${t("Grade")}: ${r.grade ?? "?"}**`, ""];
  if (r.generated) out.push(`${r.generated}${r.commit ? ` · ${r.commit.slice(0, 12)}` : ""}`, "");
  for (const s of SEVERITIES) out.push(`- ${severityLabel(s)}: ${r.counts?.[s] ?? 0}`);
  out.push("", `## ${t("Problems")}`, "");
  const list = r.findings ?? [];
  if (list.length === 0) out.push(t("No open problems in what was checked."), "");
  for (const f of list) {
    out.push(`### [${severityLabel(f.severity)}] ${oneLine(f.title)}`, "");
    const place = findingPlace(f);
    if (place) out.push(item(t("Where"), place));
    if (f.what) out.push(item(t("What"), f.what));
    if (f.why) out.push(item(t("Why it matters"), f.why));
    if (f.needs_review) out.push(`- ${t("Gunter is not sure: look before you change it.")}`);
    if (f.evidence) out.push("", `**${t("Evidence")}**`, "", block(f.evidence));
    if (f.fix) out.push("", `**${t("How to fix")}**`, "", block(f.fix));
    out.push("");
  }
  if (r.checklist?.length) {
    out.push(`## ${t("What was checked")}`, "");
    for (const c of r.checklist) out.push(`- ${c.id} ${oneLine(c.title)}: ${oneLine(c.coverage)}`);
    out.push("");
  }
  if (r.notes?.length) out.push(`## ${t("Notes")}`, "", ...r.notes.map((n) => `- ${oneLine(n)}`), "");
  return out.join("\n");
}

/** A safe file name: gunter-NAME-2026-12-23.md. */
export function reportFile(name: string, when = ""): string {
  const n = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 60); // prettier-ignore
  const day = /^\d{4}-\d{2}-\d{2}/.exec(when)?.[0];
  return ["gunter", n || "report", day].filter(Boolean).join("-") + ".md";
}

/** Saves a text as a file on this device. */
export function saveText(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: "text/markdown;charset=utf-8" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
