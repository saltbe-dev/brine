import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { api, ApiError, setUnauthorizedHandler } from "./lib/api";
import { feed } from "./lib/feed";
import { match, usePath } from "./lib/router";
import { ProjectFilesPage } from "./pages/project-files";
import { AuthPage, PairPage, Splash } from "./pages/sign-in";
import { ConnectPage } from "./pages/connect";
import { SessionsPage } from "./pages/sessions";
import { SettingsPage } from "./pages/settings";
import { TrashPage } from "./pages/trash";
import { ReviewPage, TasksPage } from "./pages/tasks";
import { MemoryPage } from "./pages/memory";
import { WelcomePage } from "./pages/welcome";
import { BrineDock, BrinePage } from "./pages/brine";
import { dock, useDock } from "./lib/brine-dock";
import { ApprovalDock } from "./components/agent";
import { ConnectRequests } from "./components/connect-requests";
import { VicentHost, VicentPage } from "./components/vicent";
import { ChipHost, ChipPage } from "./components/chip-tab";
import { GunterPage } from "./components/gunter";
import { ReviewHost } from "./components/bridge";
import { ImageBanner } from "./components/image-banner";
import { setMe, useReadOnly } from "./lib/me";
import { useNotifications } from "./lib/notify";

function Notifier() {
  useNotifications();
  return null;
}

function ReadOnlyBanner() {
  if (!useReadOnly()) return null;
  return (
    <div className="pb-safe pointer-events-none fixed inset-x-0 bottom-0 z-[60] flex justify-center px-4 sm:justify-start">
      <p className="readonly-pill mb-3">View only · this device can watch, not type</p>
    </div>
  );
}

// xterm.js is most of the bundle: load it only when a terminal opens.
const TerminalPage = lazy(() => import("./pages/terminal").then((m) => ({ default: m.TerminalPage })));

type AuthState = "checking" | "in" | "out";

export function App() {
  const route = match(usePath());
  const [auth, setAuth] = useState<AuthState>("checking");
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      feed.stop();
      setAuth("out");
    });
  }, []);

  useEffect(() => {
    // A CLI's sign-in page needs no session: it is for another computer's browser.
    if (route.name === "auth" || route.name === "connect") return;
    api
      .check()
      .then((me) => {
        setMe(me);
        setAuth("in");
      })
      .catch((e) => setAuth(e instanceof ApiError && e.status === 401 ? "out" : "in"));
  }, [route.name]);

  useEffect(() => {
    if (!error) return;
    const t = setTimeout(() => setError(null), 6000);
    return () => clearTimeout(t);
  }, [error]);

  const signedIn = useCallback(() => {
    setAuth("in");
    api
      .check()
      .then(setMe)
      .catch(() => {});
  }, []);
  const onError = useCallback((m: string) => setError(m), []);
  const docked = useDock().open;
  const readOnly = useReadOnly();
  // The full Brine page replaces the panel.
  useEffect(() => {
    if (route.name === "brine" && docked) dock.close();
  }, [route.name, docked]);

  let page;
  if (route.name === "auth") page = <AuthPage onSignedIn={signedIn} />;
  else if (route.name === "connect") page = <ConnectPage />;
  else if (auth === "checking") page = <Splash />;
  else if (auth === "out" || route.name === "pair") page = <PairPage onSignedIn={signedIn} />;
  else if (route.name === "terminal")
    page = (
      <Suspense fallback={<Splash />}>
        <TerminalPage name={route.session} onError={onError} />
      </Suspense>
    );
  else if (route.name === "files")
    page = <ProjectFilesPage key={route.project} route={route} project={route.project} onError={onError} />;
  else if (route.name === "brine") page = <BrinePage route={route} onError={onError} />;
  else if (route.name === "trash") page = <TrashPage route={route} onError={onError} />;
  else if (route.name === "tasks") page = <TasksPage route={route} onError={onError} />;
  else if (route.name === "task") page = <ReviewPage route={route} id={route.id} onError={onError} />;
  else if (route.name === "memory") page = <MemoryPage route={route} id={route.id} onError={onError} />;
  else if (route.name === "settings") page = <SettingsPage route={route} tab={route.tab} onError={onError} />;
  else if (route.name === "welcome") page = <WelcomePage onError={onError} />;
  else if (route.name === "vicent") page = <VicentPage route={route} onError={onError} />;
  else if (route.name === "chip") page = <ChipPage route={route} onError={onError} />;
  else if (route.name === "gunter") page = <GunterPage route={route} onError={onError} />;
  else page = <SessionsPage route={route} view={route.view} onError={onError} />;

  return (
    <>
      {page}
      {auth === "in" && route.name !== "auth" && route.name !== "pair" && route.name !== "connect" ? (
        <>
          <Notifier />
          <ReadOnlyBanner />
          <ImageBanner />
          {/* Kept across tabs, so coming back to Vicent does not load it again. */}
          <VicentHost route={route} />
          <ChipHost route={route} />
          {readOnly ? null : <ReviewHost onError={onError} />}
          {docked && route.name !== "brine" ? <BrineDock onError={onError} /> : null}
          {/* Ask Brine shows them inside the conversation. */}
          {docked || route.name === "brine" ? null : <ApprovalDock onError={onError} />}
          <ConnectRequests onError={onError} />
        </>
      ) : null}
      {error ? (
        <div className="pt-safe fixed inset-x-0 top-0 z-[80] flex justify-center px-4" role="alert">
          <button
            type="button"
            onClick={() => setError(null)}
            className="pop pop-in mt-3 max-w-md border-[rgb(248_113_113/0.4)] px-4 py-3 text-left text-[13px] text-[var(--t1)]"
          >
            {error}
          </button>
        </div>
      ) : null}
    </>
  );
}
