import { locale } from "../lib/i18n";
import { modelLabel } from "../lib/models";
import { Cube } from "../brand";
import { lazy, Suspense, useEffect, useState, type FormEvent, type ReactNode } from "react";
import { cn } from "../brand";
import { useAccounts } from "../lib/accounts";
import { api, type Account, type AccountID, type AccountMethod, type GitHubAccount, type GitHubRepo } from "../lib/api";
import { githubAccounts, githubLabel, githubTwice, nextGitHubID } from "../lib/github";
import { CLI_COLOR } from "./cli-cube";
import { ConfirmSheet, NewSessionSheet } from "./dialogs";
import { GitHubReposSheet } from "./github-repos";
import { Icon } from "./icons";
import { Sheet } from "./sheet";

const SignInTerminal = lazy(() => import("./sign-in-terminal"));

const ABOUT: Record<AccountID, string> = {
  claude: "Your Claude subscription (Pro, Max, Team or Enterprise) through a token, or an Anthropic API key.",
  codex: "Sign in with ChatGPT, or use an OpenAI API key.",
  gemini: "A Gemini API key from Google AI Studio.",
  antigravity: "Google's Antigravity CLI: sign in with Google in the terminal, or use a Gemini API key.",
  github:
    "Lets Brine list and clone your repositories and publish your session branches. Sessions never get this sign-in.",
};

const METHOD_LABEL: Record<AccountMethod, string> = {
  token: "Subscription token",
  api_key: "API key",
  device: "Signed in",
};

function AccountMark({ id, size = 30 }: { id: AccountID; size?: number }) {
  if (id === "github")
    return (
      <span
        className="grid shrink-0 place-items-center rounded-[10px] border border-[var(--line)] bg-[var(--raised)]"
        style={{ width: size, height: size }}
      >
        <Icon name="branch" size={Math.round(size * 0.55)} />
      </span>
    );
  return <Cube color={CLI_COLOR[id]} size={size} />;
}

function since(iso?: string): string {
  if (!iso) return "";
  return new Date(iso).toLocaleDateString(locale, { month: "short", day: "numeric", year: "numeric" });
}

/** The account cards (Settings → Accounts and the first-run guide). */
export function AccountsPanel({ onError, compact }: { onError: (m: string) => void; compact?: boolean }) {
  const list = useAccounts(onError);
  const [open, setOpen] = useState<Account | null>(null);
  const [drop, setDrop] = useState<Account | null>(null);
  // The GitHub sign-in being opened or dropped, when it is one of several.
  const [slot, setSlot] = useState("github");
  const [repos, setRepos] = useState(false);
  const [startOn, setStartOn] = useState<GitHubRepo | null>(null);
  // Sent here for one account (Vicent's "connect"): /settings/accounts#codex.
  const here = location.hash.slice(1);
  useEffect(() => {
    if (list && here) document.getElementById(`account-${here}`)?.scrollIntoView({ block: "center" });
  }, [list, here]);
  if (!list) return <div className="card h-40 animate-pulse" aria-busy="true" />;
  const gh = githubAccounts(list);
  const current = (a: Account | null) => {
    const now = a ? (list.find((x) => x.id === a.id) ?? a) : null;
    if (now?.id !== "github") return now;
    const one = gh.find((x) => x.id === slot);
    return { ...now, connected: !!one, connected_at: one?.connected_at };
  };
  const signInGitHub = (a: Account, id: string) => {
    setSlot(id);
    setOpen(a);
  };
  const dropped = drop?.id === "github" ? gh.find((x) => x.id === slot) : undefined;
  const orphans = dropped ? Object.values(drop?.projects ?? {}).filter((id) => id === dropped.id).length : 0;
  return (
    <>
      <section className="card divide">
        {list.map((a) => (
          <div key={a.id} id={`account-${a.id}`} className={cn(here === a.id && "account-here")}>
            <div className="srow">
              <AccountMark id={a.id} size={compact ? 26 : 30} />
              <div className="min-w-0 flex-1">
                <p className="h3 flex items-center gap-2 text-[13.5px] whitespace-nowrap">
                  {a.name}
                  {a.connected ? (
                    <span className="chip working sm">
                      <i className="dot" />
                      Connected
                    </span>
                  ) : null}
                </p>
                <div className="sub mt-0.5">
                  {a.connected && a.id === "github" ? (
                    gh.length > 1 ? (
                      `${gh.length} accounts. Projects use the default one unless you choose another in their settings.`
                    ) : (
                      "Each project can use a different account."
                    )
                  ) : a.connected ? (
                    <span className="mono text-[11.5px]">
                      {METHOD_LABEL[a.method ?? "device"]}
                      {a.id === "codex" && a.method === "device" ? " with ChatGPT" : ""}
                      {a.fingerprint ? ` · ${a.fingerprint}` : ""}
                      {a.connected_at ? (
                        <span className="hidden sm:inline"> · since {since(a.connected_at)}</span>
                      ) : null}
                    </span>
                  ) : compact ? null : (
                    ABOUT[a.id]
                  )}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {a.connected && a.models?.length ? (
                  <label className="flex items-center">
                    <span className="sr-only">Model for new {a.name} sessions</span>
                    <select
                      className="field h-8 w-auto text-[12.5px]"
                      title="Model for new sessions"
                      value={a.model || "default"}
                      onChange={(e) =>
                        void api.setAccountModel(a.id, e.target.value).catch((err: Error) => onError(err.message))
                      }
                    >
                      {a.models.map((m) => (
                        <option key={m} value={m}>
                          {modelLabel(m)}
                        </option>
                      ))}
                    </select>
                  </label>
                ) : null}
                {a.connected ? (
                  <>
                    {a.id === "github" ? (
                      <>
                        <button type="button" className="btn sm" onClick={() => setRepos(true)}>
                          Repositories
                        </button>
                        <button type="button" className="btn sm" onClick={() => signInGitHub(a, nextGitHubID(gh))}>
                          Add account
                        </button>
                      </>
                    ) : (
                      <>
                        <button type="button" className="btn sm" onClick={() => setOpen(a)}>
                          Change
                        </button>
                        <button
                          type="button"
                          className="icon-btn hidden sm:inline-flex"
                          aria-label={`Disconnect ${a.name}`}
                          onClick={() => setDrop(a)}
                        >
                          <Icon name="x" size={15} />
                        </button>
                      </>
                    )}
                  </>
                ) : (
                  <button
                    type="button"
                    className="btn primary sm"
                    onClick={() => (a.id === "github" ? signInGitHub(a, "github") : setOpen(a))}
                  >
                    Connect
                  </button>
                )}
              </div>
            </div>
            {a.id === "github" && gh.length > 0 ? (
              <GitHubAccounts
                accounts={gh}
                onDefault={(id) => void api.setGitHubDefault(id).catch((e: Error) => onError(e.message))}
                onSignIn={(id) => signInGitHub(a, id)}
                onDrop={(id) => {
                  setSlot(id);
                  setDrop(a);
                }}
              />
            ) : null}
          </div>
        ))}
      </section>
      {open ? (
        <ConnectSheet
          key={open.id === "github" ? slot : open.id}
          account={current(open)!}
          signIn={open.id === "github" ? slot : undefined}
          another={open.id === "github" && gh.some((x) => x.id !== slot)}
          onClose={() => setOpen(null)}
          onDisconnect={() => {
            setDrop(open);
            setOpen(null);
          }}
        />
      ) : null}
      {repos ? (
        <GitHubReposSheet
          onClose={() => setRepos(false)}
          onStart={(r) => {
            setRepos(false);
            setStartOn(r);
          }}
        />
      ) : null}
      {startOn ? <NewSessionSheet initialRepo={startOn} onClose={() => setStartOn(null)} onError={onError} /> : null}
      {drop ? (
        <ConfirmSheet
          title={`Disconnect ${dropped?.login ? githubLabel(dropped) : drop.name}?`}
          body={
            orphans > 0
              ? `Brine forgets this GitHub sign-in. Projects that use it (${orphans}) cannot push until you choose another account in their settings.`
              : drop.id === "github"
                ? "Brine forgets the GitHub sign-in. You can sign in again any time."
                : "Brine deletes the saved sign-in. Running sessions keep working until they restart; new ones will ask you to sign in inside the CLI."
          }
          action="Disconnect"
          danger
          onConfirm={() => void api.disconnectAccount(dropped?.id ?? drop.id).catch((e: Error) => onError(e.message))}
          onClose={() => setDrop(null)}
        />
      ) : null}
    </>
  );
}

/** The GitHub accounts connected, under the GitHub card. */
export function GitHubAccounts({
  accounts,
  onDefault,
  onSignIn,
  onDrop,
}: {
  accounts: GitHubAccount[];
  onDefault: (id: string) => void;
  onSignIn: (id: string) => void;
  onDrop: (id: string) => void;
}) {
  return (
    <ul className="space-y-1.5 px-4 pb-3.5" aria-label="GitHub accounts">
      {accounts.map((a) => (
        <li
          key={a.id}
          className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-[var(--r-md)] bg-[rgb(var(--ink)/0.04)] py-1.5 pr-1.5 pl-3"
        >
          <span className="mono trunc text-[12.5px] text-[var(--t1)]">{githubLabel(a)}</span>
          {a.default && accounts.length > 1 ? <span className="chip sm">Default</span> : null}
          {githubTwice(accounts, a) ? <span className="sub c-red text-[11.5px]">Same user as above</span> : null}
          <span className="sub hidden text-[11.5px] sm:inline">since {since(a.connected_at)}</span>
          <span className="flex-1" />
          {!a.default ? (
            <button type="button" className="btn sm" onClick={() => onDefault(a.id)}>
              Make default
            </button>
          ) : null}
          <button type="button" className="btn sm" onClick={() => onSignIn(a.id)}>
            Change
          </button>
          <button
            type="button"
            className="icon-btn"
            aria-label={`Disconnect ${githubLabel(a)}`}
            onClick={() => onDrop(a.id)}
          >
            <Icon name="x" size={15} />
          </button>
        </li>
      ))}
    </ul>
  );
}

function Steps({ children }: { children: ReactNode[] }) {
  return (
    <ol className="steps">
      {children.map((c, i) => (
        <li key={i}>
          <span>{c}</span>
        </li>
      ))}
    </ol>
  );
}

/** Connect one account: run the official sign-in, paste a token, or paste an API key. */
function ConnectSheet({
  account,
  signIn,
  another,
  onClose,
  onDisconnect,
}: {
  account: Account;
  /** The GitHub sign-in to run, of the several there can be. */
  signIn?: string;
  /** Other GitHub accounts are connected already. */
  another?: boolean;
  onClose: () => void;
  onDisconnect: () => void;
}) {
  const first: AccountMethod = account.method ?? account.methods[0] ?? "api_key";
  const [method, setMethod] = useState<AccountMethod>(first);
  const [running, setRunning] = useState(false);
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const [wasConnected] = useState(account.connected && account.method === "device");
  // Brine saves the token `claude setup-token` prints by itself: a new one
  // shows as a new fingerprint (or connection time) in the account event.
  const [before] = useState(() => `${account.fingerprint ?? ""}|${account.connected_at ?? ""}`);

  // A device sign-in finishes inside the terminal; the account event tells us.
  useEffect(() => {
    const again = !!signIn && `${account.fingerprint ?? ""}|${account.connected_at ?? ""}` !== before;
    if (method === "device" && account.connected && account.method === "device" && (!wasConnected || again))
      setDone(true);
    if (
      method === "token" &&
      account.connected &&
      account.method === "token" &&
      `${account.fingerprint ?? ""}|${account.connected_at ?? ""}` !== before
    )
      setDone(true);
  }, [account, method, wasConnected, before, signIn]);

  const save = (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    api
      .connectAccount(account.id, method, secret)
      .then(() => {
        setSecret("");
        onClose();
      })
      .catch((err: Error) => setError(err.message))
      .finally(() => setBusy(false));
  };

  const terminal = running ? (
    <Suspense fallback={<div className="h-[300px] rounded-[var(--r-md)] bg-[var(--term-bg)]" />}>
      <SignInTerminal
        account={signIn ?? account.id}
        onEnd={() => setRunning(false)}
        codeField={account.id === "claude" && method === "token" ? "Paste the code here" : undefined}
      />
    </Suspense>
  ) : null;

  const startButton = (label: string) =>
    running ? null : (
      <button type="button" className="btn wide" onClick={() => setRunning(true)}>
        <Icon name="term" size={15} /> {label}
      </button>
    );

  const secretForm = (label: string, placeholder: string, hint: ReactNode) => (
    <form onSubmit={save} className="space-y-3">
      <label className="block">
        <span className="label mb-2 block">{label}</span>
        <input
          className="field mono"
          type="password"
          value={secret}
          onChange={(e) => setSecret(e.target.value)}
          placeholder={placeholder}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
        />
        <span className="sub mt-1.5 block">{hint}</span>
      </label>
      {error ? <p className="sub c-red">{error}</p> : null}
      <button type="submit" className="btn primary lg wide" disabled={busy || secret.trim().length < 16}>
        {busy ? "Saving…" : "Save"}
      </button>
    </form>
  );

  const kept = "Stored encrypted on this computer and given only to the CLI inside your sessions. Never shown again.";

  return (
    <Sheet title={`Connect ${account.name}`} onClose={onClose} wide>
      <div className="space-y-4">
        {account.methods.length > 1 ? (
          <div className="seg wide" role="group" aria-label="How to connect">
            {account.methods.map((m) => (
              <button
                key={m}
                type="button"
                aria-pressed={method === m}
                onClick={() => {
                  setMethod(m);
                  setError(null);
                  setRunning(false);
                }}
              >
                {m === "api_key"
                  ? "API key"
                  : account.id === "codex"
                    ? "ChatGPT"
                    : account.id === "antigravity"
                      ? "Google"
                      : "Subscription"}
              </button>
            ))}
          </div>
        ) : null}

        {account.id === "claude" && method === "token" ? (
          done ? (
            <div className="space-y-4">
              <div className="note">
                <Icon name="check" size={15} />
                <span>{account.name} is connected.</span>
              </div>
              <button type="button" className="btn primary lg wide" onClick={onClose}>
                Done
              </button>
            </div>
          ) : (
            <>
              <Steps>
                {[
                  <>
                    Start the sign-in. It runs the official <span className="code">claude setup-token</span> in a
                    throwaway container.
                  </>,
                  <>Open the sign-in page and approve.</>,
                  <>Paste the code the page gives you below. Brine saves the token by itself.</>,
                ]}
              </Steps>
              {startButton("Start sign-in")}
              {terminal}
              <details className="sub">
                <summary className="cursor-pointer">Paste a token yourself</summary>
                <div className="mt-3">{secretForm("Token", "sk-ant-oat01-…", kept)}</div>
              </details>
            </>
          )
        ) : null}

        {method === "api_key" ? (
          <>
            <p className="sub">
              {account.id === "claude"
                ? "Create a key in the Anthropic Console. Usage is billed by Anthropic, not your subscription."
                : account.id === "codex"
                  ? "Create a key in the OpenAI platform. Usage is billed per request."
                  : "Create a key in Google AI Studio. Usage is billed per request."}
            </p>
            {secretForm("API key", account.id === "gemini" || account.id === "antigravity" ? "AIza…" : "sk-…", kept)}
          </>
        ) : null}

        {method === "device" ? (
          done ? (
            <div className="space-y-4">
              <div className="note">
                <Icon name="check" size={15} />
                <span>{account.name} is connected.</span>
              </div>
              <button type="button" className="btn primary lg wide" onClick={onClose}>
                Done
              </button>
            </div>
          ) : (
            <>
              {account.id === "codex" ? (
                <div className="note">
                  <Icon name="info" size={15} />
                  <span>
                    Turn on device code sign-in once in your ChatGPT security settings. OpenAI documents ChatGPT sign-in
                    for automation as an advanced use; an API key is the documented route.
                  </span>
                </div>
              ) : null}
              {account.id === "antigravity" ? (
                <div className="note">
                  <Icon name="info" size={15} />
                  <span>
                    Google&rsquo;s terms limit using a personal Google sign-in through other software. Brine only runs
                    the official CLI, where you sign in yourself, but an API key is the route Google documents.
                  </span>
                </div>
              ) : null}
              {another ? (
                <div className="note">
                  <Icon name="info" size={15} />
                  <span>
                    GitHub approves the account your browser has open. Switch to the one you want on github.com first,
                    or open the link in a private window.
                  </span>
                </div>
              ) : null}
              <Steps>
                {account.id === "codex"
                  ? [
                      <>
                        Start the sign-in. It runs the official <span className="code">codex login --device-auth</span>.
                      </>,
                      <>Open the link it shows, on any device, and type the one-time code.</>,
                      <>Approve. This window updates by itself.</>,
                    ]
                  : account.id === "antigravity"
                    ? [
                        <>
                          Start the sign-in. It runs the official <span className="code">agy login --no-browser</span>.
                        </>,
                        <>
                          Open the link it shows, sign in with Google, and paste the code it gives you into the
                          terminal.
                        </>,
                        <>This window updates by itself once the CLI says you are signed in.</>,
                      ]
                    : [
                        <>
                          Start the sign-in. It runs the official <span className="code">gh auth login</span>.
                        </>,
                        <>Open github.com/login/device, on any device, and type the one-time code it shows.</>,
                        <>Approve. This window updates by itself.</>,
                      ]}
              </Steps>
              {startButton("Start sign-in")}
              {terminal}
              <p className="sub">The sign-in is kept in a folder on this computer that Brine mounts but never opens.</p>
            </>
          )
        ) : null}
        {account.connected ? (
          <button type="button" className="btn ghost danger wide sm:hidden" onClick={onDisconnect}>
            Disconnect {account.name}
          </button>
        ) : null}
      </div>
    </Sheet>
  );
}
