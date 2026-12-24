import { Cube, cn } from "../brand";
import { useEffect, useState, type FormEvent } from "react";
import { useAccounts } from "../lib/accounts";
import { api, type GitHubRepo, type TrashSettings } from "../lib/api";
import { navigate } from "../lib/router";
import { CLI_LABEL, userProjects, type CLI, type Folder, type Project, type Session } from "../lib/sessions";
import { CLI_COLOR } from "./cli-cube";
import { GitHubRepoPicker } from "./github-repos";
import { Icon } from "./icons";
import { LocalModelPicker } from "./local-ai";
import { NewRepo } from "./new-repo";
import { Field, Sheet } from "./sheet";

type OnError = (msg: string) => void;

const CLIS: CLI[] = ["claude", "codex", "gemini", "antigravity", "local", "shell"];

/** The project name Brine gives a cloned repository (as the server does). */
export function repoSlug(full: string): string {
  const name = full.split("/")[1] ?? "";
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

export function NewSessionSheet({
  projects: given,
  initialProject,
  initialRepo,
  onClose,
  onError,
}: {
  /** Fetched when left out. */
  projects?: Project[];
  initialProject?: string;
  /** Start on this GitHub repository. */
  initialRepo?: GitHubRepo;
  onClose: () => void;
  onError: OnError;
}) {
  const [fetched, setFetched] = useState<Project[] | null>(null);
  useEffect(() => {
    if (!given) api.projects().then(setFetched, (e: Error) => onError(e.message));
  }, [given, onError]);
  // Brine's own workspace is not a project to work on (unless asked for by name).
  const projects = (given ?? fetched ?? []).filter((p) => p.name === initialProject || userProjects([p]).length);
  const accounts = useAccounts();
  const github = accounts?.find((a) => a.id === "github")?.connected ?? false;
  // Until the user picks, follow what is there: a project when there is one.
  const [picked, setSource] = useState<"project" | "github" | null>(initialRepo ? "github" : null);
  const loaded = given !== undefined || fetched !== null;
  const source = picked ?? (!initialProject && loaded && projects.length === 0 ? "github" : "project");
  const [project, setProject] = useState(initialProject ?? projects[0]?.name ?? "");
  useEffect(() => {
    if (!project && projects[0]) setProject(projects[0].name);
  }, [project, projects]);
  const [repo, setRepo] = useState<GitHubRepo | null>(initialRepo ?? null);
  const [cli, setCli] = useState<CLI>("claude");
  const [model, setModel] = useState("");
  const [name, setName] = useState("");
  const [cloning, setCloning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const account = accounts?.find((a) => a.id === cli);
  const fromGitHub = source === "github";
  const target = fromGitHub ? (repo?.project ?? repoSlug(repo?.full_name ?? "")) : project;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const start = (p: string) => {
      onClose(); // the card appears live as it starts
      api
        .createSession(p, cli, name.trim() || undefined, cli === "local" ? model : undefined)
        .catch((err: Error) => onError(err.message));
    };
    if (!fromGitHub) return start(project);
    if (!repo) return;
    if (repo.project) return start(repo.project);
    // Not cloned yet: clone it (once), then start on the new project.
    setCloning(true);
    setError(null);
    api
      .cloneRepo(repo.full_name, repo.account)
      .then((p) => start(p.name))
      .catch((err: Error) => {
        setError(err.message);
        setCloning(false);
      });
  };

  return (
    <Sheet title="New session" onClose={onClose} wide>
      <form onSubmit={submit} className="space-y-5">
        <fieldset disabled={cloning} className="min-w-0 space-y-5">
          <fieldset className="min-w-0">
            <legend className="label mb-2">Agent</legend>
            <div className="grid grid-cols-2 gap-2">
              {CLIS.map((c) => (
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
                    name="cli"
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
          {cli === "local" ? (
            <LocalModelPicker
              value={model}
              onChange={setModel}
              onSettings={() => {
                onClose();
                navigate("/settings/local-ai");
              }}
            />
          ) : null}
          {account && !account.connected ? (
            <div className="note">
              <Icon name="info" size={15} />
              <span>
                {account.name} isn&apos;t connected, so it will ask you to sign in inside the session.{" "}
                <button
                  type="button"
                  className="link"
                  onClick={() => {
                    onClose();
                    navigate("/settings/accounts");
                  }}
                >
                  Connect it
                </button>{" "}
                to skip that.
              </span>
            </div>
          ) : null}
          <div>
            <div className="mb-2 flex items-center justify-between gap-2">
              <span className="label">Work on</span>
              <div className="seg" role="group" aria-label="Work on">
                <button type="button" aria-pressed={!fromGitHub} onClick={() => setSource("project")}>
                  Project
                </button>
                <button type="button" aria-pressed={fromGitHub} onClick={() => setSource("github")}>
                  GitHub
                </button>
              </div>
            </div>
            {!fromGitHub ? (
              projects.length ? (
                <select
                  value={project}
                  onChange={(e) => setProject(e.target.value)}
                  className="field"
                  aria-label="Project"
                >
                  {projects.map((p) => (
                    <option key={p.id} value={p.name}>
                      {p.name}
                    </option>
                  ))}
                </select>
              ) : (
                <p className="sub">No projects yet. Pick a repository from GitHub, or add a folder under Projects.</p>
              )
            ) : github ? (
              <GitHubRepoPicker selected={repo?.full_name} onSelect={setRepo} />
            ) : (
              <div className="note">
                <Icon name="info" size={15} />
                <span>
                  Connect GitHub to pick one of your repositories.{" "}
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
            )}
          </div>
          <Field label="Name (optional)">
            <input
              value={name}
              onChange={(e) => setName(e.target.value.toLowerCase())}
              placeholder={`${target || "session"}-n`}
              pattern="[a-z0-9][a-z0-9\-]{0,39}"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="field mono"
            />
          </Field>
        </fieldset>
        {error ? <p className="sub c-red">{error}</p> : null}
        <button
          type="submit"
          className="btn primary lg wide"
          disabled={cloning || (fromGitHub ? !repo || !github : !project) || (cli === "local" && !model)}
        >
          {cloning
            ? `Cloning ${repo?.full_name ?? ""}…`
            : fromGitHub && repo && !repo.project
              ? `Clone ${repo.full_name} and start ${CLI_LABEL[cli]}`
              : `Start ${CLI_LABEL[cli]}`}
        </button>
      </form>
    </Sheet>
  );
}

export function AddProjectSheet({ onClose, onError }: { onClose: () => void; onError: OnError }) {
  const [path, setPath] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [source, setSource] = useState<"folder" | "new">("folder");
  const github = useAccounts()?.find((a) => a.id === "github")?.connected ?? false;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    api
      .addProject(path.trim(), name.trim() || undefined)
      .then(onClose)
      .catch((err: Error) => onError(err.message))
      .finally(() => setBusy(false));
  };
  return (
    <Sheet title="Add a project" onClose={onClose}>
      <div className="seg mb-4" role="group" aria-label="Where the project is">
        <button type="button" aria-pressed={source === "folder"} onClick={() => setSource("folder")}>
          Folder on this computer
        </button>
        <button type="button" aria-pressed={source === "new"} onClick={() => setSource("new")}>
          New on GitHub
        </button>
      </div>
      {source === "folder" ? (
        <form onSubmit={submit} className="space-y-4">
          <Field
            label="Folder on this computer"
            hint="A git repository. Each session works on its own copy and branch."
          >
            <input
              value={path}
              onChange={(e) => setPath(e.target.value)}
              placeholder="/Users/you/code/my-app"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="field mono"
              required
            />
          </Field>
          <Field label="Name (optional)">
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="my-app" className="field" />
          </Field>
          <button type="submit" className="btn primary lg wide" disabled={!path.trim() || busy}>
            Add project
          </button>
        </form>
      ) : github ? (
        <NewRepo onCreated={onClose} />
      ) : (
        <div className="note">
          <Icon name="info" size={15} />
          <span>
            Connect GitHub to create a repository.{" "}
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
      )}
    </Sheet>
  );
}

export function FolderNameSheet({
  title,
  initial = "",
  action,
  onSubmit,
  onClose,
}: {
  title: string;
  initial?: string;
  action: string;
  onSubmit: (name: string) => Promise<unknown>;
  onClose: () => void;
}) {
  const [name, setName] = useState(initial);
  const [error, setError] = useState<string | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    onSubmit(name.trim())
      .then(onClose)
      .catch((err: Error) => setError(err.message));
  };
  return (
    <Sheet title={title} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Name" hint={error ? <span className="c-red">{error}</span> : "Up to 40 characters."}>
          <input value={name} onChange={(e) => setName(e.target.value)} maxLength={40} className="field" required />
        </Field>
        <button type="submit" className="btn primary lg wide" disabled={!name.trim()}>
          {action}
        </button>
      </form>
    </Sheet>
  );
}

/** Folder choices, subfolders indented under their parent. */
export function folderOptions(folders: readonly Folder[]): { id: string; label: string; depth: number }[] {
  const out: { id: string; label: string; depth: number }[] = [{ id: "", label: "Unfiled (top level)", depth: 0 }];
  for (const f of folders.filter((x) => !x.parent_id)) {
    out.push({ id: f.id, label: f.name, depth: 0 });
    for (const c of folders.filter((x) => x.parent_id === f.id)) out.push({ id: c.id, label: c.name, depth: 1 });
  }
  return out;
}

export function MoveSheet({
  what,
  current,
  folders,
  onMove,
  onClose,
}: {
  what: string;
  current: string;
  folders: readonly Folder[];
  onMove: (folderId: string) => Promise<unknown>;
  onClose: () => void;
}) {
  const [error, setError] = useState<string | null>(null);
  return (
    <Sheet title={`Move ${what}`} onClose={onClose}>
      <ul className="-mx-1 max-h-[50vh] overflow-auto">
        {folderOptions(folders).map((o) => (
          <li key={o.id || "top"}>
            <button
              type="button"
              className="menu-item"
              style={{ paddingLeft: 10 + o.depth * 20 }}
              aria-current={o.id === current ? "true" : undefined}
              onClick={() =>
                void onMove(o.id)
                  .then(onClose)
                  .catch((e: Error) => setError(e.message))
              }
            >
              <Icon name={o.id ? "folder" : "layers"} size={15} />
              <span className="trunc flex-1">{o.label}</span>
              {o.id === current ? <Icon name="check" size={15} /> : null}
            </button>
          </li>
        ))}
      </ul>
      {error ? <p className="sub c-red mt-3">{error}</p> : null}
    </Sheet>
  );
}

export function DeleteSessionSheet({
  session,
  onClose,
  onError,
}: {
  session: Session;
  onClose: () => void;
  onError: OnError;
}) {
  const [trash, setTrash] = useState<TrashSettings | null>(null);
  useEffect(() => {
    api
      .settings()
      .then((s) => setTrash(s.trash))
      .catch(() => setTrash({ enabled: true, days: 30 }));
  }, []);
  const remove = (mode: "trash" | "keep" | "purge") => {
    onClose();
    api.remove(session.id, mode).catch((e: Error) => onError(e.message));
  };
  return (
    <Sheet title={`Delete ${session.name}?`} onClose={onClose}>
      <p className="mb-5 text-[13px] leading-relaxed text-[var(--t2)]">
        The container stops and goes away. Its workspace holds the branch <span className="code">{session.branch}</span>{" "}
        and any uncommitted work.
      </p>
      {trash === null ? (
        <div className="h-28" />
      ) : (
        <div className="grid gap-2">
          {trash.enabled ? (
            <button type="button" className="btn primary lg" onClick={() => remove("trash")}>
              <Icon name="trash" size={15} /> Move to the trash
            </button>
          ) : null}
          {trash.enabled ? (
            <p className="sub mb-2 text-center">
              {trash.days
                ? `You can restore it for ${trash.days} days.`
                : "You can restore it until you empty the trash."}
            </p>
          ) : null}
          <button type="button" className="btn lg" onClick={() => remove("keep")}>
            Delete, keep the workspace on disk
          </button>
          <button type="button" className="btn danger lg" onClick={() => remove("purge")}>
            Delete everything now
          </button>
          <button type="button" className="btn ghost" onClick={onClose}>
            Cancel
          </button>
        </div>
      )}
    </Sheet>
  );
}

export function ConfirmSheet({
  title,
  body,
  action,
  danger,
  onConfirm,
  onClose,
}: {
  title: string;
  body: string;
  action: string;
  danger?: boolean;
  onConfirm: () => void;
  onClose: () => void;
}) {
  return (
    <Sheet title={title} onClose={onClose}>
      <p className="mb-5 text-[13px] leading-relaxed text-[var(--t2)]">{body}</p>
      <div className="grid gap-2">
        <button
          type="button"
          className={cn("btn lg", danger ? "danger-solid" : "primary")}
          onClick={() => {
            onClose();
            onConfirm();
          }}
        >
          {action}
        </button>
        <button type="button" className="btn ghost" onClick={onClose}>
          Cancel
        </button>
      </div>
    </Sheet>
  );
}
