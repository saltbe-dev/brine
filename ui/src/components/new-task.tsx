import { Cube, cn } from "../brand";
import { useEffect, useState, type FormEvent } from "react";
import { useAccounts } from "../lib/accounts";
import { api } from "../lib/api";
import { setPrefs, TASK_CLIS, usePrefs } from "../lib/prefs";
import { navigate } from "../lib/router";
import { t } from "../lib/i18n";
import { AGENT_PROJECT, CLI_LABEL, type CLI, type Project } from "../lib/sessions";
import { CLI_COLOR } from "./cli-cube";
import { Icon } from "./icons";
import { Field, Sheet } from "./sheet";

/** Time limits offered, in minutes. */
export const TIME_LIMITS = [15, 30, 60, 120, 240, 480] as const;

export function limitLabel(min: number): string {
  return min < 60 ? `${min} minutes` : min === 60 ? t("1 hour") : `${min / 60} hours`;
}

/** Write a task and leave: it runs in its own session and comes back for review. */
export function NewTaskSheet({
  projects: given,
  initialProject,
  onClose,
  onError,
}: {
  /** Fetched when left out. */
  projects?: Project[];
  initialProject?: string;
  onClose: () => void;
  onError: (m: string) => void;
}) {
  const [fetched, setFetched] = useState<Project[] | null>(null);
  useEffect(() => {
    if (!given) api.projects().then(setFetched, (e: Error) => onError(e.message));
  }, [given, onError]);
  const projects = (given ?? fetched ?? []).filter((p) => p.name !== AGENT_PROJECT);
  const prefs = usePrefs();
  const accounts = useAccounts();
  const [project, setProject] = useState(initialProject ?? "");
  const [prompt, setPrompt] = useState("");
  const [cli, setCli] = useState<CLI>(prefs.taskCli);
  const [limit, setLimit] = useState(60);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const chosen = project || projects[0]?.name || "";
  const account = accounts?.find((a) => a.id === cli);
  // A project that is not on GitHub: approving merges the branch here.
  const [local, setLocal] = useState(false);
  useEffect(() => {
    setLocal(false);
    if (!chosen) return;
    let live = true;
    api
      .projectPublish(chosen)
      .then((r) => live && setLocal(r.publish === "local"))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [chosen]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!chosen || !prompt.trim()) return;
    setBusy(true);
    setError(null);
    setPrefs({ taskCli: cli });
    api
      .createTask({ project: chosen, prompt, cli, timeout_min: limit })
      .then(() => {
        onClose();
        navigate("/tasks");
      })
      .catch((err: Error) => {
        setError(err.message);
        setBusy(false);
      });
  };

  return (
    <Sheet title="New task" onClose={onClose} wide>
      <form onSubmit={submit} className="space-y-5">
        <fieldset disabled={busy} className="min-w-0 space-y-5">
          <p className="sub -mt-2">
            It runs on its own in a fresh session and comes back as a summary and a diff for you to review.
          </p>
          <Field label="Project">
            <select className="field w-full" value={chosen} onChange={(e) => setProject(e.target.value)}>
              {projects.length === 0 ? <option value="">No projects yet</option> : null}
              {projects.map((p) => (
                <option key={p.id} value={p.name}>
                  {p.name}
                </option>
              ))}
            </select>
            {local ? (
              <p className="sub mt-1.5" role="status">
                This project has no GitHub remote: approving will merge the task into its checked-out branch here.
              </p>
            ) : null}
          </Field>
          <Field label="What should it do?" hint="The first line becomes the title.">
            <textarea
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              rows={7}
              maxLength={32768}
              required
              placeholder={"Fix the login redirect loop\nAdd a test that reproduces it first."}
              autoCapitalize="sentences"
              className="w-full"
            />
          </Field>
          <fieldset className="min-w-0">
            <legend className="label mb-2">Agent</legend>
            <div className="grid grid-cols-2 gap-2">
              {TASK_CLIS.map((c) => (
                <label
                  key={c}
                  className={cn(
                    "flex cursor-pointer items-center gap-2.5 rounded-[var(--r-md)] border px-3 py-2.5 text-[13px] transition-colors",
                    cli === c
                      ? "border-[rgb(var(--ink)/0.3)] bg-[rgb(var(--ink)/0.08)] text-[var(--t1)]"
                      : "border-[var(--line)] text-[var(--t2)] hover:bg-[rgb(var(--ink)/0.04)]",
                  )}
                >
                  <input
                    type="radio"
                    name="task-cli"
                    value={c}
                    checked={cli === c}
                    onChange={() => setCli(c)}
                    className="sr-only"
                  />
                  <Cube color={CLI_COLOR[c]} size={20} />
                  {CLI_LABEL[c]}
                </label>
              ))}
            </div>
          </fieldset>
          {account && !account.connected ? (
            <div className="note">
              <Icon name="info" size={15} />
              <span>
                {account.name} isn&apos;t connected: the task will stop and wait for you to sign in.{" "}
                <button
                  type="button"
                  className="link"
                  onClick={() => {
                    onClose();
                    navigate("/settings/accounts");
                  }}
                >
                  Connect it
                </button>
              </span>
            </div>
          ) : null}
          <Field label="Time limit" hint="Past it, the task is handed to you.">
            <select className="field w-full" value={limit} onChange={(e) => setLimit(Number(e.target.value))}>
              {TIME_LIMITS.map((m) => (
                <option key={m} value={m}>
                  {limitLabel(m)}
                </option>
              ))}
            </select>
          </Field>
        </fieldset>
        {error ? (
          <div className="note c-red" role="alert">
            <Icon name="info" size={15} />
            <span>{error}</span>
          </div>
        ) : null}
        <div className="flex justify-end gap-2">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !chosen || !prompt.trim()}>
            {busy ? "Queueing…" : "Queue task"}
          </button>
        </div>
      </form>
    </Sheet>
  );
}
