import { useState, type FormEvent } from "react";
import { useAccounts } from "../lib/accounts";
import { useAgentInfo } from "../lib/agent";
import { api } from "../lib/api";
import { githubAccounts, githubLabel } from "../lib/github";
import { useFeed } from "../lib/feed";
import { navigate } from "../lib/router";
import { AGENT_PROJECT, plural, type Project } from "../lib/sessions";
import { taskStore, useTasks } from "../lib/tasks";
import { CopyIcon, copyTitle } from "./copy";
import { useCopy } from "../lib/use-copy";
import { ProjectUpdate } from "./project-update";
import { Field, Sheet } from "./sheet";
import { Switch } from "./status";

/** A project's name, folder, how its tasks publish, default-branch pushes, and removal. */
export function ProjectSettingsSheet({
  project: p,
  onClose,
  onError,
}: {
  project: Project;
  onClose: () => void;
  onError: (m: string) => void;
}) {
  const { sessions } = useFeed();
  const { info, set } = useAgentInfo();
  const tasks = useTasks();
  const [copyState, copy] = useCopy();
  const accounts = useAccounts();
  const github = githubAccounts(accounts);
  // What this project chose ("": the default account), which may be gone.
  const chosen = accounts?.find((a) => a.id === "github")?.projects?.[p.id] ?? "";
  const gone = !!chosen && !github.some((a) => a.id === chosen);
  const standard = github.find((a) => a.default);
  const [name, setName] = useState(p.name);
  const [saving, setSaving] = useState(false);
  const [removing, setRemoving] = useState<"ask" | "busy" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const own = p.name !== AGENT_PROJECT;
  // Live sessions; the server also counts the trash (restoring needs the project).
  const used = [...sessions.values()].filter((s) => s.project_id === p.id).length;

  const rename = (e: FormEvent) => {
    e.preventDefault();
    const next = name.trim();
    if (!next || next === p.name) return;
    setSaving(true);
    setError(null);
    api
      .renameProject(p.id, next)
      .then((q) => {
        if (location.pathname === `/p/${encodeURIComponent(p.name)}`)
          navigate(`/p/${encodeURIComponent(q.name)}`, true);
        onClose();
      })
      .catch((err: Error) => setError(err.message))
      .finally(() => setSaving(false));
  };
  const remove = () => {
    setRemoving("busy");
    api
      .removeProject(p.id)
      .then(() => {
        onClose();
        navigate("/");
      })
      .catch((err: Error) => {
        setError(err.message);
        setRemoving(null);
      });
  };

  return (
    <Sheet title="Project settings" onClose={onClose}>
      <div className="space-y-5">
        <p className="sub -mt-2">
          {plural(used, "session")}
          {own ? "" : " · Brine's own workspace: it cannot be renamed or removed."}
        </p>
        <form onSubmit={rename} className="space-y-2">
          <Field label="Name">
            <div className="flex gap-2">
              <input
                value={name}
                onChange={(e) => setName(e.target.value.toLowerCase())}
                pattern="[a-z0-9][a-z0-9\-]{0,39}"
                disabled={!own}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="field mono min-w-0 flex-1"
              />
              {own ? (
                <button type="submit" className="btn" disabled={saving || !name.trim() || name.trim() === p.name}>
                  {saving ? "Saving…" : "Rename"}
                </button>
              ) : null}
            </div>
          </Field>
        </form>
        <Field label="Folder" hint="Sessions start from a copy of this repository; it is never changed by them.">
          <div className="flex items-center gap-2">
            <code className="field mono trunc flex-1 select-all">{p.host_path}</code>
            <button
              type="button"
              className="icon-btn"
              aria-label="Copy the folder path"
              title={copyTitle(copyState)}
              onClick={() => copy(p.host_path)}
            >
              <CopyIcon state={copyState} size={15} />
            </button>
          </div>
        </Field>
        {own && (github.length > 1 || gone) ? (
          <Field label="GitHub account" hint="Used to update this project, push its sessions and open pull requests.">
            <select
              className="field"
              value={chosen}
              onChange={(e) =>
                void api.setProjectGitHub(p.id, e.target.value).catch((err: Error) => onError(err.message))
              }
            >
              <option value="">{standard ? `Default (${githubLabel(standard)})` : "Default"}</option>
              {github.map((a) => (
                <option key={a.id} value={a.id}>
                  {githubLabel(a)}
                </option>
              ))}
              {gone ? (
                <option value={chosen} disabled>
                  Disconnected account: choose another
                </option>
              ) : null}
            </select>
          </Field>
        ) : null}
        {own ? <ProjectUpdate project={p} /> : null}
        {own && tasks.loaded && !tasks.unavailable ? (
          <div className="card p-3.5">
            <div className="flex items-start gap-3">
              <div className="min-w-0 flex-1">
                <p className="h3 text-[13.5px]">Push straight to the default branch</p>
                <p className="sub mt-1">
                  When you approve a task, push its work to the default branch instead of opening a pull request.
                </p>
              </div>
              <Switch
                label="Push straight to the default branch"
                on={!!tasks.pushDefault[p.id]}
                onChange={(v) =>
                  void api
                    .setTaskPush(p.id, v)
                    .then((r) => taskStore.set({ pushDefault: { ...tasks.pushDefault, [p.id]: r.on } }))
                    .catch((e: Error) => onError(e.message))
                }
              />
            </div>
            <p className="sub mt-2 text-[11.5px]">
              Off by default. A pull request is safer: you can read it again on GitHub, and checks run before anything
              lands.
            </p>
          </div>
        ) : null}
        {own ? (
          <div className="card p-3.5">
            <div className="flex items-start gap-3">
              <div className="min-w-0 flex-1">
                <p className="h3 text-[13.5px]">Allow pushes to the default branch without asking</p>
                <p className="sub mt-1">
                  Off by default. Brine and its sessions may then push to the default branch here. Force pushes are
                  never made.
                </p>
              </div>
              <Switch
                label="Allow pushes to the default branch without asking"
                on={!!info?.default_push[p.id]}
                disabled={!info}
                onChange={(v) =>
                  void api
                    .setDefaultPush(p.id, v)
                    .then(set)
                    .catch((e: Error) => onError(e.message))
                }
              />
            </div>
            <p className="sub mt-2 text-[11.5px]">
              Commits are always allowed. Publishing a session&apos;s own branch never needs this switch.
            </p>
          </div>
        ) : null}
        {error ? <p className="sub c-red">{error}</p> : null}
        {own ? (
          <div className="flex items-center gap-2 border-t border-[var(--line)] pt-4">
            {removing ? (
              <>
                <span className="sub flex-1">Brine forgets {p.name}. The folder on disk stays.</span>
                <button type="button" className="btn sm" onClick={() => setRemoving(null)}>
                  Cancel
                </button>
                <button type="button" className="btn sm danger" disabled={removing === "busy"} onClick={remove}>
                  Remove
                </button>
              </>
            ) : (
              <>
                <button
                  type="button"
                  className="btn sm danger"
                  disabled={used > 0}
                  title={used > 0 ? "Delete its sessions first, in the trash too" : undefined}
                  onClick={() => setRemoving("ask")}
                >
                  Remove project…
                </button>
                {used > 0 ? (
                  <span className="sub">Delete its {plural(used, "session")} first, in the trash too.</span>
                ) : null}
                <span className="flex-1" />
                <button type="button" className="btn sm" onClick={onClose}>
                  Done
                </button>
              </>
            )}
          </div>
        ) : null}
      </div>
    </Sheet>
  );
}
