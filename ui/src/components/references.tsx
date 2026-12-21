// The picker for Vicent's references: a repository a project in Vicent may
// read while it designs. Vicent's page only asks ({vicentPickRepo}); the list
// of Brine's projects and GitHub repositories stays here.
import { useEffect, useMemo, useState } from "react";
import { api, type GitHubRepo, type ReferenceSource, type VicentReference } from "../lib/api";
import type { Project } from "../lib/sessions";
import { Icon } from "./icons";
import { Sheet } from "./sheet";

interface Choice {
  key: string;
  label: string;
  hint: string;
  source: ReferenceSource;
}

/** The choices: Brine's projects, then GitHub repositories that are not one. */
export function referenceChoices(projects: Project[], repos: GitHubRepo[], query: string): Choice[] {
  const q = query.trim().toLowerCase();
  const out: Choice[] = projects.map((p) => ({
    key: "p:" + p.id,
    label: p.name,
    hint: "Project in Brine",
    source: { kind: "project", id: p.id },
  }));
  for (const r of repos) {
    if (r.project) continue; // already a project
    out.push({
      key: "gh:" + r.full_name,
      label: r.full_name,
      hint: r.private ? "Private on GitHub" : "On GitHub",
      source: { kind: "github", id: r.full_name, account: r.account },
    });
  }
  return q ? out.filter((c) => c.label.toLowerCase().includes(q)) : out;
}

export function ReferencePicker({ project, onClose }: { project: string; onClose: () => void }) {
  const [projects, setProjects] = useState<Project[]>([]);
  const [repos, setRepos] = useState<GitHubRepo[]>([]);
  const [refs, setRefs] = useState<VicentReference[]>([]);
  const [query, setQuery] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState("");

  useEffect(() => {
    void api.projects().then(setProjects, () => {});
    void api.githubRepos("").then(
      (r) => setRepos(r.repos),
      () => {},
    ); // no GitHub account: projects only
    void api.references(project).then(
      (r) => setRefs(r.references),
      () => {},
    );
  }, [project]);

  const choices = useMemo(() => referenceChoices(projects, repos, query), [projects, repos, query]);
  const has = (s: ReferenceSource) => refs.some((r) => r.source.kind === s.kind && r.source.id === s.id);

  const act = async (key: string, f: () => Promise<unknown>) => {
    setBusy(key);
    setError("");
    try {
      await f();
      setRefs((await api.references(project)).references);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Something went wrong.");
    } finally {
      setBusy(null);
    }
  };

  return (
    <Sheet title="Give Vicent a repository" onClose={onClose}>
      <p className="mb-3 text-[13px] text-[var(--t2)]">
        Vicent reads it while it designs this project: the latest commit's files, without .env files or keys.
      </p>
      {refs.length > 0 ? (
        <div className="mb-4 space-y-1.5">
          <p className="label">Given to this project</p>
          {refs.map((r) => (
            <div key={r.id} className="flex items-center gap-2 text-[13px]">
              <Icon name="folder" size={14} />
              <span className="min-w-0 flex-1 truncate">{r.name}</span>
              <span className="mono hidden text-[11.5px] text-[var(--t3)] sm:inline">{r.commit.slice(0, 7)}</span>
              <button
                type="button"
                className="btn sm ghost"
                disabled={busy !== null}
                onClick={() => void act("r:" + r.id, () => api.refreshReference(project, r.id))}
              >
                <Icon name="refresh" size={13} /> {busy === "r:" + r.id ? "Sending…" : "Refresh"}
              </button>
              <button
                type="button"
                className="btn sm ghost"
                disabled={busy !== null}
                onClick={() => void act("x:" + r.id, () => api.removeReference(project, r.id))}
              >
                Remove
              </button>
            </div>
          ))}
        </div>
      ) : null}
      <input
        className="field mb-2"
        placeholder="Search projects and repositories"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        autoFocus
      />
      {error ? <p className="chat-error mb-2 text-[13px]">{error}</p> : null}
      <div className="max-h-[50vh] space-y-1 overflow-y-auto">
        {choices.length === 0 ? <p className="text-[13px] text-[var(--t3)]">Nothing found.</p> : null}
        {choices.map((c) => (
          <button
            key={c.key}
            type="button"
            className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-[13px] hover:bg-[var(--sink)] disabled:opacity-60"
            disabled={busy !== null || has(c.source)}
            onClick={() => void act(c.key, () => api.addReference(project, c.source))}
          >
            <span className="min-w-0 flex-1 truncate">{c.label}</span>
            <span className="text-[11.5px] text-[var(--t3)]">
              {busy === c.key ? "Sending…" : has(c.source) ? "Given" : c.hint}
            </span>
          </button>
        ))}
      </div>
    </Sheet>
  );
}
