import { useEffect } from "react";
import { ProjectFiles } from "../components/files";
import { Icon } from "../components/icons";
import { AppShell, PageTitle } from "../components/shell";
import { useFeed } from "../lib/feed";
import { navigate, viewPath, type Route } from "../lib/router";

/** /p/<project>/files: the project's main, edited by hand (components/files.tsx). */
export function ProjectFilesPage({
  route,
  project,
  onError,
}: {
  route: Route;
  project: string;
  onError: (m: string) => void;
}) {
  const { projects, loaded } = useFeed();
  const p = projects.find((x) => x.name === project);
  useEffect(() => {
    if (loaded && !p) navigate("/", true);
  }, [loaded, p]);
  const back = viewPath({ kind: "project", name: project });
  return (
    <AppShell route={route} bare onError={onError} title={<PageTitle sub={project}>Files</PageTitle>}>
      <div className="flex min-h-0 flex-1 flex-col lg:pt-2.5 lg:pr-1.5 lg:pb-1.5 lg:pl-2.5">
        <div className="hidden h-11 shrink-0 items-center gap-2 lg:flex">
          <button
            type="button"
            className="icon-btn -ml-1"
            aria-label={`Back to ${project}`}
            onClick={() => navigate(back)}
          >
            <Icon name="back" size={16} />
          </button>
          <h1 className="h1 trunc text-[20px]">
            <span className="text-[var(--t3)]">{project}</span> / Files
          </h1>
        </div>
        {p ? <ProjectFiles key={p.id} project={p} onError={onError} /> : null}
      </div>
    </AppShell>
  );
}
