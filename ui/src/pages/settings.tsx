import { cn } from "../brand";
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  api,
  type Address,
  type Device,
  type DeviceRole,
  type Identity,
  type NetStatus,
  type PairCode,
  type SaltbeStatus,
  type Settings,
  type UpdateState,
  type Usage,
  type WatchSettings,
} from "../lib/api";
import { roleBlocked } from "../lib/devices";
import {
  countMemories,
  memorySettingsOf,
  memorySwitch,
  memoryVisible,
  useMemorySettings,
  useMemoryStatus,
} from "../lib/memory";
import { useReadOnly } from "../lib/me";
import { useFeed, useFeedEvent } from "../lib/feed";
import {
  chime,
  disablePush,
  enablePush,
  enableSystemNotifications,
  pushUnavailable,
  setMuted,
  testPush,
} from "../lib/notify";
import { locale } from "../lib/i18n";
import { setPrefs, usePrefs, type Theme } from "../lib/prefs";
import { navigate, SETTINGS_TABS, type Route, type SettingsTab } from "../lib/router";
import { ago, AGENT_PROJECT, formatBytes, plural } from "../lib/sessions";
import { shortCommit, updates, useUpdate } from "../lib/update";
import { AccountsPanel } from "../components/accounts";
import { AgentPanel } from "../components/agent";
import { ConfirmSheet } from "../components/dialogs";
import { FORGET_ALL_NOTE, forgetProjectNote, MemorySettingsView } from "../components/memory-parts";
import { MenuButton } from "../components/menu";
import { ChipPanel } from "../components/chip";
import { CopyButton } from "../components/copy";
import { Icon, type IconName } from "../components/icons";
import { LanguagePicker } from "../components/language";
import { LocalAIPanel } from "../components/local-ai";
import { AppShell, PageTitle } from "../components/shell";
import { Switch } from "../components/status";
import { VicentStorage } from "../components/vicent";

const TABS: Record<SettingsTab, { label: string; icon: IconName; lead: string }> = {
  accounts: {
    label: "Accounts",
    icon: "key",
    lead: "Connect the AI CLIs to your own accounts. Each CLI signs in with its official tool; Brine keeps the result on this computer.",
  },
  agent: {
    label: "Brine agent",
    icon: "chat",
    lead: "The agent that drives your sessions, and what it (or any orchestrator you connect) may do without asking.",
  },
  devices: { label: "Devices", icon: "phone", lead: "Phones and computers that can open this Brine server." },
  memory: {
    label: "Memory",
    icon: "memory",
    lead: "Short notes about what your sessions decided and fixed, kept per project in one file on this computer.",
  },
  "local-ai": {
    label: "Local AI (beta)",
    icon: "spark",
    lead: "Experimental. Download open models and run them on this computer with Ollama, for free and without sending your code anywhere.",
  },
  notifications: {
    label: "Notifications",
    icon: "bell",
    lead: "How this device tells you a session needs you or finished. Saved per device; each one chooses its own.",
  },
  network: {
    label: "Network",
    icon: "net",
    lead: "Where Brine can be reached from. Everything is off until you turn it on.",
  },
  storage: { label: "Storage", icon: "disk", lead: "What Brine keeps on this computer, and how to get space back." },
  theme: {
    label: "Theme and language",
    icon: "palette",
    lead: "Saved on this device. Other paired devices keep their own.",
  },
  updates: {
    label: "Updates",
    icon: "refresh",
    lead: "Brine updates itself (from its release, or by rebuilding its source), then restarts. Sessions keep running.",
  },
  account: {
    label: "Saltbe account",
    icon: "user",
    lead: "Optional. Brine is free and open source, and everything on this computer works without an account.",
  },
};

export function SettingsPage({
  route,
  tab,
  onError,
}: {
  route: Route;
  tab: SettingsTab;
  onError: (m: string) => void;
}) {
  const update = useUpdate();
  // The Saltbe account tab is listed unless the account is turned off (BRINE_SALTBE_URL=off).
  const [saltbe, setSaltbe] = useState(false);
  useEffect(() => {
    api
      .saltbe()
      .then((s) => setSaltbe(s.available || s.signed_in))
      .catch(() => {});
  }, []);
  const tabs: SettingsTab[] = saltbe || tab === "account" ? [...SETTINGS_TABS, "account"] : SETTINGS_TABS;
  return (
    <AppShell route={route} onError={onError} title={<PageTitle>Settings</PageTitle>}>
      <div className="flex min-h-full flex-col gap-4 lg:flex-row lg:gap-0 lg:overflow-hidden lg:rounded-[var(--r-xl)] lg:border lg:border-[var(--line)] lg:bg-[var(--panel)] lg:shadow-[var(--edge)]">
        <nav
          aria-label="Settings"
          className="flex gap-1 overflow-x-auto [scrollbar-width:none] lg:w-[196px] lg:shrink-0 lg:flex-col lg:gap-0.5 lg:border-r lg:border-[var(--line)] lg:px-2.5 lg:py-3.5"
        >
          {tabs.map((t) => (
            <button
              key={t}
              type="button"
              className="nav w-auto shrink-0 lg:w-full"
              aria-current={t === tab ? "page" : undefined}
              onClick={() => navigate(`/settings/${t}`, true)}
            >
              <Icon name={TABS[t].icon} />
              {TABS[t].label}
              {t === "updates" && update?.available ? <i className="upd-dot" aria-label="update available" /> : null}
            </button>
          ))}
        </nav>
        <div className="min-w-0 flex-1 lg:overflow-auto lg:px-7 lg:pt-5 lg:pb-10">
          <div key={tab} className="view-in flex max-w-[820px] flex-col gap-3.5">
            <header className="mb-1">
              <h2 className="h1">{TABS[tab].label}</h2>
              <p className="sub mt-1 text-[12.5px]">{TABS[tab].lead}</p>
            </header>
            {tab === "accounts" ? (
              <AccountsPanel onError={onError} />
            ) : tab === "agent" ? (
              <AgentPanel onError={onError} />
            ) : tab === "devices" ? (
              <DevicesTab onError={onError} />
            ) : tab === "memory" ? (
              <MemoryTab onError={onError} />
            ) : tab === "local-ai" ? (
              <LocalAIPanel onError={onError} />
            ) : tab === "notifications" ? (
              <NotificationsTab onError={onError} />
            ) : tab === "network" ? (
              <NetworkTab onError={onError} />
            ) : tab === "account" ? (
              <SaltbeTab onError={onError} />
            ) : tab === "storage" ? (
              <StorageTab onError={onError} />
            ) : tab === "updates" ? (
              <UpdatesTab onError={onError} />
            ) : (
              <ThemeTab />
            )}
          </div>
        </div>
      </div>
    </AppShell>
  );
}

function Row({
  icon,
  title,
  sub,
  right,
  children,
}: {
  icon?: IconName;
  title: ReactNode;
  sub?: ReactNode;
  right?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div>
      <div className="srow">
        {icon ? (
          <span className="ic">
            <Icon name={icon} size={16} />
          </span>
        ) : null}
        <div className="min-w-0 flex-1">
          <p className="h3 text-[13.5px]">{title}</p>
          {sub ? <div className="sub mt-0.5">{sub}</div> : null}
        </div>
        {right}
      </div>
      {children ? <div className="px-4 pb-4">{children}</div> : null}
    </div>
  );
}

// ---------------------------------------------------------------- devices

function useCountdown(until: string | undefined): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!until) return;
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [until]);
  return until ? Math.max(0, Math.round((Date.parse(until) - now) / 1000)) : 0;
}

/** Why this Brine cannot update itself, in the language of the screen. */
function whyText(u: UpdateState): string {
  const [a = "", b = ""] = u.why_args ?? [];
  switch (u.why_code) {
    case "no-checkout":
      return `This Brine is neither a release build nor installed from source (no checkout in ${a}). To switch to release updates, run: ${b}`;
    case "not-source":
      return `${a} is not Brine's source.`;
    case "no-bin":
      return `This brine (${a}) does not run from a bin folder, so the installer would not replace it.`;
    default:
      return u.why ?? "";
  }
}

function DevicesTab({ onError }: { onError: (m: string) => void }) {
  const [code, setCode] = useState<PairCode | null>(null);
  const [base, setBase] = useState<string | undefined>(undefined);
  const [mode, setMode] = useState<"qr" | "code">("qr");
  const [role, setRole] = useState<DeviceRole>("full");
  const [devices, setDevices] = useState<{ devices: Device[]; current?: string } | null>(null);
  const [me, setMe] = useState<Identity | null>(null);
  const [revoking, setRevoking] = useState<Device | null>(null);
  const left = useCountdown(code?.expires_at);

  const newCode = useCallback(
    (b?: string, r: DeviceRole = role) =>
      api
        .pairCode(b, r)
        .then(setCode)
        .catch((e: Error) => onError(e.message)),
    [onError, role],
  );
  const loadDevices = useCallback(() => {
    api
      .devices()
      .then(setDevices)
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(() => {
    void newCode(undefined, "full");
    loadDevices();
    api
      .check()
      .then(setMe)
      .catch(() => {});
  }, [loadDevices]); // the first code only; later ones come from the buttons
  useFeedEvent("device.revoked", loadDevices);
  useFeedEvent("device.changed", loadDevices);
  useFeedEvent("network.changed", () => void newCode(base));

  const reachable = code?.addresses.filter((a) => a.kind !== "local") ?? [];
  const expired = code !== null && left === 0;
  // A QR to 127.0.0.1 opens nothing on a phone: only with an address it can reach.
  const showQr = mode === "qr" && reachable.length > 0 && !!code?.qr_svg;
  const chars = (code?.code ?? "").replace("-", "").split("");

  return (
    <>
      <section className="glass p-6" aria-label="Add a device">
        <div className="tile">
          <Icon name="phone" size={20} />
        </div>
        <h3 className="mt-4 text-[18px] font-medium tracking-tight text-[var(--t1)]">Add a device</h3>
        <p className="sub mt-1 text-[13px]">Pair a phone or another computer with this Brine server.</p>
        {code && reachable.length === 0 ? (
          <div className="note mt-4">
            <Icon name="info" size={15} />
            <span>
              Brine is only reachable from this computer right now. Turn on Local network or Tailscale first, then pair.{" "}
              <button type="button" className="link" onClick={() => navigate("/settings/network")}>
                Open Network
              </button>
            </span>
          </div>
        ) : null}
        <div className="seg wide mt-4" role="group" aria-label="How to pair">
          <button type="button" aria-pressed={mode === "qr"} onClick={() => setMode("qr")}>
            <Icon name="qr" size={15} /> Scan QR
          </button>
          <button type="button" aria-pressed={mode === "code"} onClick={() => setMode("code")}>
            <Icon name="key" size={15} /> Type code
          </button>
        </div>
        <div className="seg wide mt-2" role="group" aria-label="What the device may do">
          <button
            type="button"
            aria-pressed={role === "full"}
            onClick={() => {
              setRole("full");
              void newCode(base, "full");
            }}
          >
            <Icon name="key" size={15} /> Full access
          </button>
          <button
            type="button"
            aria-pressed={role === "view"}
            onClick={() => {
              setRole("view");
              void newCode(base, "view");
            }}
          >
            <Icon name="eye" size={15} /> View only
          </button>
        </div>
        <div className="mt-4 flex flex-col gap-4 sm:flex-row sm:items-center">
          {showQr && code?.qr_svg ? (
            <span
              className={cn("qr self-center transition-opacity sm:self-auto", expired && "opacity-20")}
              role="img"
              aria-label="QR code that opens the pairing page"
              // The SVG is generated by Brine's own QR encoder.
              dangerouslySetInnerHTML={{ __html: code.qr_svg }}
            />
          ) : null}
          <div className="min-w-0 flex-1">
            <p className="sub mb-2.5 text-[12.5px]">
              {showQr
                ? "Point the phone camera at the code, or open the address and type:"
                : "On the other device, open this address and type the code:"}
            </p>
            <div className={cn("codebox", expired && "opacity-30")} aria-label={`Pairing code ${code?.code ?? ""}`}>
              {chars.map((c, i) => (
                <span key={i} className="contents">
                  {i === 4 ? <i /> : null}
                  <b>{c}</b>
                </span>
              ))}
              {code ? (
                <CopyButton text={code.code} label="" className="icon-btn ml-1 self-center" ariaLabel="Copy code" />
              ) : null}
            </div>
            <div className="mt-3 flex flex-wrap items-center gap-3">
              <span className="font-mono text-[11.5px] text-[var(--t3)]">
                <Icon name="clock" size={13} className="mr-1 inline -translate-y-px" />
                {expired ? "Expired" : `Expires in ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}`}
              </span>
              <button type="button" className="btn sm" onClick={() => void newCode(base)}>
                <Icon name="refresh" size={13} /> New code
              </button>
            </div>
            {code?.url ? (
              <p className="mt-3 flex items-center gap-1.5 font-mono text-[11.5px] text-[var(--t3)]">
                <Icon name="lock" size={12} />
                <span className="trunc">{code.url.replace(/#.*/, "")}</span>
              </p>
            ) : null}
            {reachable.length > 1 ? (
              <label className="mt-3 flex items-center gap-2">
                <span className="sub">Open over</span>
                <select
                  className="field h-8 w-auto"
                  value={base ?? reachable[0]?.url}
                  onChange={(e) => {
                    setBase(e.target.value);
                    void newCode(e.target.value);
                  }}
                >
                  {reachable.map((a: Address) => (
                    <option key={a.url} value={a.url}>
                      {a.kind === "lan" ? "Local network" : a.kind === "tailscale" ? "Tailscale" : "Cloudflare"} ·{" "}
                      {a.url}
                    </option>
                  ))}
                </select>
              </label>
            ) : null}
          </div>
        </div>
        <p className="sub mt-4 border-t border-[var(--line)] pt-3">
          {role === "view"
            ? "One use, ten minutes. A view-only device can watch sessions and get notifications, but cannot type, approve or change anything."
            : "One use, ten minutes. A paired device can open terminals, type and manage sessions."}
        </p>
      </section>

      <section aria-label="Paired devices">
        <h3 className="h3 mb-2 mt-2">
          Paired devices <span className="t4 font-mono text-[12px]">{devices?.devices.length ?? ""}</span>
        </h3>
        <ul className="card divide">
          {me?.owner ? (
            <li>
              <Row
                icon="monitor"
                title="This computer"
                sub="Signed in with the owner link · always allowed"
                right={<span className="sub">You</span>}
              />
            </li>
          ) : null}
          {devices?.devices.map((d) => (
            <li key={d.id}>
              <Row
                icon={/iphone|android|pixel|phone|ipad/i.test(d.name) ? "phone" : "monitor"}
                title={
                  <>
                    {d.name}
                    {d.role === "view" ? <span className="tag view ml-2">view only</span> : null}
                    {d.id === devices.current ? (
                      <span className="t4 ml-2 text-[11px] font-normal">this device</span>
                    ) : null}
                  </>
                }
                sub={`Paired ${ago(d.created_at)} · last seen ${ago(d.last_seen_at)}`}
                right={
                  me?.read_only ? null : (
                    <MenuButton
                      label={`Access for ${d.name}`}
                      icon="chev-d"
                      text={(d.role ?? "full") === "view" ? "View only" : "Full access"}
                      items={[
                        ...(["full", "view"] as const).map((r) => {
                          const blocked = roleBlocked(devices.devices, d, devices.current, r);
                          return {
                            label: r === "full" ? "Full access" : "View only",
                            desc:
                              r === "full"
                                ? "Open terminals, type, approve, publish"
                                : "Watch sessions and output. No typing, no approvals",
                            checked: (d.role ?? "full") === r,
                            hint: blocked ?? undefined,
                            onSelect: () => {
                              if (blocked) return onError(`${blocked}. Give another device full access first.`);
                              if ((d.role ?? "full") === r) return;
                              api
                                .setDeviceRole(d.id, r)
                                .then(loadDevices)
                                .catch((e: Error) => onError(e.message));
                            },
                          };
                        }),
                        "sep" as const,
                        {
                          label: d.id === devices.current ? "Sign out" : "Revoke",
                          desc: d.id === devices.current ? "Signs this device out" : "Signs this device out at once",
                          danger: true,
                          onSelect: () => setRevoking(d),
                        },
                      ]}
                    />
                  )
                }
              />
            </li>
          ))}
          {devices && devices.devices.length === 0 && !me?.owner ? (
            <li className="sub px-4 py-4">No devices paired yet.</li>
          ) : null}
        </ul>
        <p className="sub mt-2">Revoking signs the device out at once. Its sessions keep running on this computer.</p>
      </section>
      {revoking ? (
        <ConfirmSheet
          title={revoking.id === devices?.current ? "Sign out of this device?" : `Revoke ${revoking.name}?`}
          body="It is signed out at once and needs a new pairing code to come back. Sessions keep running."
          action={revoking.id === devices?.current ? "Sign out" : "Revoke"}
          danger
          onConfirm={() => {
            const mine = revoking.id === devices?.current;
            (mine ? api.signOut() : api.revokeDevice(revoking.id))
              .then(() => (mine ? location.reload() : loadDevices()))
              .catch((e: Error) => onError(e.message));
          }}
          onClose={() => setRevoking(null)}
        />
      ) : null}
    </>
  );
}

// ---------------------------------------------------------------- network

function Check({ ok, children, sub }: { ok: boolean; children: ReactNode; sub?: ReactNode }) {
  return (
    <li className="flex gap-2.5">
      <span
        className={cn(
          "mt-0.5 flex size-[18px] shrink-0 items-center justify-center rounded-full",
          ok ? "bg-[var(--primary)] text-[var(--on-primary)]" : "border border-[var(--g-500)] text-[var(--t4)]",
        )}
      >
        {ok ? <Icon name="check" size={11} stroke={3} /> : null}
      </span>
      <span className="text-[12.5px] text-[var(--t2)]">
        {children}
        {sub ? <span className="sub block text-[11.5px]">{sub}</span> : null}
      </span>
    </li>
  );
}

function NetworkTab({ onError }: { onError: (m: string) => void }) {
  const [net, setNet] = useState<NetStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const load = useCallback(() => {
    api
      .network()
      .then(setNet)
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(() => load(), [load]);
  useFeedEvent("network.changed", (d) => setNet(d as NetStatus));
  // Tailscale moves through states on its own; poll while it settles.
  const settling = net?.tailscale.enabled && !["running", "error", "needs-login"].includes(net.tailscale.state);
  useEffect(() => {
    if (!settling) return;
    const t = setInterval(load, 2000);
    return () => clearInterval(t);
  }, [settling, load]);

  const change = (p: Parameters<typeof api.setNetwork>[0]) => {
    setBusy(true);
    api
      .setNetwork(p)
      .then(setNet)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  if (!net) return <div className="card h-60 animate-pulse opacity-60" />;
  const local = net.addresses.find((a) => a.kind === "local");
  const ts = net.tailscale;

  return (
    <>
      <section className="card">
        <Row
          icon="monitor"
          title="This computer"
          sub={<span className="font-mono text-[11.5px]">{local?.url ?? "http://localhost:7433"} · always on</span>}
          right={<Switch on label="This computer" onChange={() => {}} disabled />}
        />
      </section>

      <section className="card divide">
        <Row
          icon="wifi"
          title="Local network"
          sub={
            net.lan.enabled && net.lan.addresses?.length ? (
              <span className="font-mono text-[11.5px]">{net.lan.addresses.join("  ")}</span>
            ) : (
              "Other devices on your Wi-Fi"
            )
          }
          right={
            <Switch on={net.lan.enabled} label="Local network" disabled={busy} onChange={(v) => change({ lan: v })} />
          }
        >
          <div className="note">
            <Icon name="info" size={15} />
            <span>
              Plain HTTP on your network: fine for a browser tab at home. Installing the phone app and notifications
              need HTTPS, which Tailscale or Cloudflare Tunnel give you.
            </span>
          </div>
          {net.lan.error ? <p className="sub c-red mt-2">{net.lan.error}</p> : null}
        </Row>
      </section>

      <section className="card divide">
        <Row
          icon="shield"
          title="Tailscale"
          sub="Private HTTPS address on your tailnet. Nothing is exposed to the internet."
          right={
            <div className="flex items-center gap-3">
              {ts.enabled ? (
                <span
                  className={cn(
                    "chip",
                    ts.state === "running" ? "working" : ts.state === "error" ? "error" : "starting",
                  )}
                >
                  <i className="dot" />
                  {ts.state === "running" ? "Connected" : ts.state === "needs-login" ? "Sign in" : ts.state}
                </span>
              ) : null}
              <Switch on={ts.enabled} label="Tailscale" disabled={busy} onChange={(v) => change({ tailscale: v })} />
            </div>
          }
        >
          {ts.enabled && ts.state === "needs-login" && ts.auth_url ? (
            <div className="flex flex-wrap items-center gap-3">
              <a className="btn primary" href={ts.auth_url} target="_blank" rel="noreferrer">
                Sign in to Tailscale <Icon name="ext" size={14} />
              </a>
              <span className="sub">Approve this computer as “{ts.hostname}”, then come back here.</span>
            </div>
          ) : null}
          {ts.enabled && ts.state === "running" ? (
            <div className="space-y-3">
              {ts.url ? (
                <div className="flex flex-wrap items-center gap-2">
                  <span className="field mono flex-1">
                    <Icon name="lock" size={13} className="text-[var(--t3)]" />
                    <span className="trunc">{ts.url}</span>
                  </span>
                  <CopyButton text={ts.url} />
                  <a className="btn" href={ts.url} target="_blank" rel="noreferrer">
                    <Icon name="ext" size={14} /> Open
                  </a>
                </div>
              ) : null}
              <ul className="space-y-2">
                <Check ok sub={ts.dns_name}>
                  Signed in to Tailscale as “{ts.hostname}”
                </Check>
                <Check ok={ts.magic_dns}>MagicDNS {ts.magic_dns ? "is on" : "is off"}</Check>
                <Check
                  ok={ts.https}
                  sub={
                    ts.https
                      ? "Note: certificate names are public (certificate transparency logs)."
                      : "Turn on MagicDNS and HTTPS Certificates in the Tailscale admin console."
                  }
                >
                  HTTPS certificates {ts.https ? "are on" : "are off"}
                </Check>
              </ul>
              <div className="flex gap-2">
                <button type="button" className="btn sm" onClick={load}>
                  <Icon name="refresh" size={13} /> Check again
                </button>
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() =>
                    void api
                      .tailscaleLogout()
                      .then(setNet)
                      .catch((e: Error) => onError(e.message))
                  }
                >
                  Sign out of Tailscale
                </button>
              </div>
            </div>
          ) : null}
          {ts.enabled && ts.state !== "running" && ts.state !== "needs-login" ? (
            <p className="sub">{ts.error ?? "Starting Tailscale…"}</p>
          ) : null}
        </Row>
      </section>

      <CloudflareCard net={net} setNet={setNet} onError={onError} />
    </>
  );
}

function CloudflareCard({
  net,
  setNet,
  onError,
}: {
  net: NetStatus;
  setNet: (n: NetStatus) => void;
  onError: (m: string) => void;
}) {
  const cf = net.cloudflare;
  const [hostname, setHostname] = useState(cf.hostname ?? "");
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [test, setTest] = useState<string | null>(null);
  const ready = cf.has_token && !!cf.hostname;

  const save = (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    api
      .setNetwork({ cloudflare: { enabled: cf.enabled, hostname: hostname.trim(), token: token.trim() || undefined } })
      .then((n) => {
        setNet(n);
        setToken("");
      })
      .catch((err: Error) => onError(err.message))
      .finally(() => setBusy(false));
  };
  const toggle = (v: boolean) => {
    setBusy(true);
    api
      .setNetwork({ cloudflare: { enabled: v, hostname: cf.hostname ?? hostname.trim() } })
      .then(setNet)
      .catch((err: Error) => onError(err.message))
      .finally(() => setBusy(false));
  };

  return (
    <section className="card divide">
      <Row
        icon="cloud"
        title="Cloudflare Tunnel"
        sub="Public HTTPS address on a domain you own. Works without installing anything on the phone."
        right={
          <div className="flex items-center gap-3">
            {cf.enabled ? (
              <span
                className={cn(
                  "chip",
                  cf.state === "connected"
                    ? "working"
                    : cf.state === "error" || cf.state === "missing"
                      ? "error"
                      : "starting",
                )}
              >
                <i className="dot" />
                {cf.state}
              </span>
            ) : !ready ? (
              <span className="pill cursor-default">Not set up</span>
            ) : null}
            <Switch on={cf.enabled} label="Cloudflare Tunnel" disabled={busy || !ready} onChange={toggle} />
          </div>
        }
      >
        {!cf.installed ? (
          <div className="note mb-4">
            <Icon name="warn" size={15} />
            <span>
              <span className="code">cloudflared</span> is not installed on this computer. Install it first, for example
              with <span className="code">brew install cloudflared</span>.
            </span>
          </div>
        ) : null}
        <div className="grid gap-6 md:grid-cols-2">
          <div>
            <p className="label mb-3">Setup · about 5 minutes</p>
            <ol className="steps">
              <li>
                <span>In Cloudflare Zero Trust, open Networks → Tunnels and create a tunnel (type: cloudflared).</span>
              </li>
              <li>
                <span>
                  Add a public hostname on your domain, for example <span className="code">brine.example.com</span>,
                  pointing to <span className="code">http://localhost:7433</span>.
                </span>
              </li>
              <li>
                <span>Protect it with a Cloudflare Access policy (only your email).</span>
              </li>
              <li>
                <span>Copy the tunnel token and paste it here. Brine runs the tunnel itself.</span>
              </li>
            </ol>
          </div>
          <form onSubmit={save} className="space-y-3">
            <label className="block">
              <span className="label mb-2 block">Public hostname</span>
              <input
                className="field mono"
                value={hostname}
                onChange={(e) => setHostname(e.target.value)}
                placeholder="brine.example.com"
                autoCapitalize="none"
                spellCheck={false}
              />
            </label>
            <label className="block">
              <span className="label mb-2 block">Tunnel token</span>
              <input
                className="field mono"
                type="password"
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder={
                  cf.has_token ? "Saved · paste a new one to replace it" : "Paste tunnel token (starts with eyJ…)"
                }
                autoComplete="off"
                spellCheck={false}
              />
              <span className="sub mt-1.5 block">Stored encrypted on this computer and never shown again.</span>
            </label>
            <div className="flex flex-wrap gap-2">
              <button
                type="submit"
                className="btn primary"
                disabled={busy || !hostname.trim() || (!token.trim() && !cf.has_token)}
              >
                Save
              </button>
              {cf.enabled ? (
                <button
                  type="button"
                  className="btn"
                  onClick={() => {
                    setTest("Testing…");
                    api
                      .cloudflareTest()
                      .then((r) => setTest(r.detail))
                      .catch((e: Error) => setTest(e.message));
                  }}
                >
                  Test
                </button>
              ) : null}
            </div>
            {test ? <p className="sub">{test}</p> : null}
            {cf.error ? <p className="sub c-red">{cf.error}</p> : null}
          </form>
        </div>
      </Row>
    </section>
  );
}

// ---------------------------------------------------------------- storage

const TRASH_DAYS = [7, 14, 30, 90, 0];

function StorageTab({ onError }: { onError: (m: string) => void }) {
  const [u, setU] = useState<Usage | null>(null);
  const [s, setS] = useState<Settings | null>(null);
  const [trashNames, setTrashNames] = useState<string[]>([]);
  const [confirm, setConfirm] = useState(false);
  const [pick, setPick] = useState<{ trash: boolean; spares: boolean }>({ trash: true, spares: false });
  const [cleaning, setCleaning] = useState(false);
  const trashCount = trashNames.length;
  const load = useCallback(() => {
    api
      .storage()
      .then(setU)
      .catch((e: Error) => onError(e.message));
    api
      .settings()
      .then(setS)
      .catch((e: Error) => onError(e.message));
    api
      .trash()
      .then((t) => setTrashNames(t.map((x) => x.name)))
      .catch(() => {});
  }, [onError]);
  useEffect(() => load(), [load]);

  const setTrash = (t: Settings["trash"]) =>
    api
      .setTrash(t)
      .then(setS)
      .catch((e: Error) => onError(e.message));

  if (!u || !s) return <div className="card h-60 animate-pulse opacity-60" />;
  const usable = { trash: trashCount > 0 && u.trash > 0, spares: u.spares > 0 };
  const chosen = (pick.trash && usable.trash ? u.trash : 0) + (pick.spares && usable.spares ? u.spares : 0);
  const clean = async () => {
    setCleaning(true);
    try {
      if (pick.trash && usable.trash) await api.emptyTrash();
      if (pick.spares && usable.spares) await api.dropSpares();
    } catch (e) {
      onError((e as Error).message);
    } finally {
      setCleaning(false);
      load();
    }
  };
  const cleanRow = (
    key: keyof typeof pick,
    icon: IconName,
    title: string,
    sub: string,
    size: number,
    off: boolean,
    extra?: ReactNode,
  ) => (
    <li className="srow">
      <input
        type="checkbox"
        className="size-4 accent-[var(--primary)]"
        checked={pick[key] && !off}
        disabled={off}
        aria-label={`Clean ${title}`}
        onChange={(e) => setPick({ ...pick, [key]: e.target.checked })}
      />
      <span className="ic">
        <Icon name={icon} size={16} />
      </span>
      <div className="min-w-0 flex-1">
        <p className="h3 trunc text-[13.5px]">{title}</p>
        <p className="sub">{sub}</p>
      </div>
      {extra}
      <span className="w-16 text-right font-mono text-[12px] text-[var(--t2)]">{formatBytes(size)}</span>
    </li>
  );
  const parts = [
    {
      label: "Sessions",
      v: u.live,
      sub: `${Object.keys(u.sessions).length - trashCount} workspaces`,
      c: "var(--w-300)",
    },
    { label: "Trash", v: u.trash, sub: plural(trashCount, "session"), c: "var(--g-300)" },
    { label: "Spare clones", v: u.spares, sub: "pre-warmed copies", c: "var(--g-600)" },
  ];
  const total = Math.max(u.total, 1);

  return (
    <>
      <section className="card p-4">
        <p className="label">Used by Brine · estimate</p>
        <div className="mt-2 flex flex-wrap items-end gap-x-4 gap-y-1">
          <p className="font-mono text-[30px] leading-none font-medium text-[var(--t1)]">{formatBytes(u.total)}</p>
          <p className="sub ml-auto font-mono text-[11px]">measured {ago(u.at)}</p>
        </div>
        <div className="stack mt-4" role="img" aria-label="Storage breakdown">
          {parts.map((p) =>
            p.v > 0 ? <i key={p.label} style={{ width: `${(100 * p.v) / total}%`, background: p.c }} /> : null,
          )}
        </div>
        <div className="mt-3 grid grid-cols-3 gap-3">
          {parts.map((p) => (
            <div key={p.label}>
              <p className="flex items-center gap-1.5 text-[11.5px] text-[var(--t3)]">
                <i className="size-2 rounded-[2px]" style={{ background: p.c }} />
                {p.label}
              </p>
              <p className="mt-1 font-mono text-[14px] text-[var(--t1)]">{formatBytes(p.v)}</p>
              <p className="sub text-[11px]">{p.sub}</p>
            </div>
          ))}
        </div>
        <p className="sub mt-3 text-[11.5px]">
          The container image and CLI logins are not counted. There is no storage quota. After an update, Brine keeps
          the image of the current and the previous version and removes older ones that no session uses.
        </p>
      </section>

      <section className="card" aria-label="Clean up">
        <div className="flex items-start gap-3 p-4 pb-2">
          <span className="ic">
            <Icon name="broom" size={16} />
          </span>
          <div className="min-w-0 flex-1">
            <p className="h3 text-[13.5px]">Clean up</p>
            <p className="sub">
              Free up to {formatBytes(u.trash + u.spares)}. Live sessions and their work are never touched.
            </p>
          </div>
        </div>
        <ul className="divide">
          {cleanRow(
            "trash",
            "trash",
            "Trash",
            trashCount
              ? `${plural(trashCount, "deleted session")}: ${trashNames.slice(0, 4).join(", ")}${trashCount > 4 ? "…" : ""}`
              : "Empty",
            u.trash,
            !trashCount,
            <button type="button" className="link text-[12px]" onClick={() => navigate("/trash")}>
              Review
            </button>,
          )}
          {cleanRow(
            "spares",
            "copy",
            "Spare clones",
            "Pre-warmed project copies that make new sessions start fast. They come back after your next session.",
            u.spares,
            u.spares <= 0,
          )}
        </ul>
        <div className="flex flex-wrap items-center gap-3 border-t border-[var(--line)] p-4">
          <span className="sub">
            Selected <b className="font-mono text-[var(--t1)]">{formatBytes(chosen)}</b> of{" "}
            {formatBytes(u.trash + u.spares)}
          </span>
          <span className="flex-1" />
          <button
            type="button"
            className="btn primary"
            disabled={cleaning || chosen <= 0}
            onClick={() => (pick.trash && trashCount ? setConfirm(true) : void clean())}
          >
            <Icon name="broom" size={14} /> {cleaning ? "Cleaning…" : `Clean up ${formatBytes(chosen)}`}
          </button>
        </div>
      </section>

      <VicentStorage onError={onError} />

      <section className="card divide">
        <Row
          icon="trash"
          title="Keep deleted sessions in the trash"
          sub="Then remove them for good. Turn off to delete immediately."
          right={
            <div className="flex items-center gap-3">
              <select
                className="field h-8 w-auto"
                value={s.trash.days}
                disabled={!s.trash.enabled}
                aria-label="Days in the trash"
                onChange={(e) => void setTrash({ ...s.trash, days: Number(e.target.value) })}
              >
                {TRASH_DAYS.map((d) => (
                  <option key={d} value={d}>
                    {d ? `${d} days` : "Until I empty it"}
                  </option>
                ))}
              </select>
              <Switch on={s.trash.enabled} label="Trash" onChange={(v) => void setTrash({ ...s.trash, enabled: v })} />
            </div>
          }
        />
        <Row
          icon="shield"
          title="Sessions act without asking"
          sub={
            s.full_access
              ? "Claude, Codex and Gemini run commands and edit files without asking first. Each session is its own container with its own copy of the project."
              : "The CLIs ask before commands and edits; you answer from the session card or the terminal."
          }
          right={
            <Switch
              on={s.full_access}
              label="Sessions act without asking"
              onChange={(v) =>
                void api
                  .setFullAccess(v)
                  .then(setS)
                  .catch((e: Error) => onError(e.message))
              }
            />
          }
        />
        <Row
          icon="user"
          title="Bring my CLI setup into sessions"
          sub={
            s.host_setup
              ? "New and restarted sessions get your global instructions, agents, commands and skills from this computer (on WSL, from Windows when Linux has none), read-only. Never your sign-ins or settings."
              : "Sessions start without your global CLI instructions. Turn on to bring them in, read-only."
          }
          right={
            <Switch
              on={s.host_setup}
              label="Bring my CLI setup into sessions"
              onChange={(v) =>
                void api
                  .setHostSetup(v)
                  .then(setS)
                  .catch((e: Error) => onError(e.message))
              }
            />
          }
        />
        <Row
          icon="eye"
          title="Watching devices can open previews"
          sub={
            s.preview_viewers
              ? "View-only devices can open a session's preview. Clicking in a site can change its data."
              : "View-only devices cannot open a session's preview, since clicking in a site can change its data."
          }
          right={
            <Switch
              on={s.preview_viewers === true}
              label="Watching devices can open previews"
              onChange={(v) =>
                void api
                  .setPreviewViewers(v)
                  .then(setS)
                  .catch((e: Error) => onError(e.message))
              }
            />
          }
        />
        <Row
          icon="layers"
          title="Session limit"
          sub={`At most ${s.max_active} sessions run or start at once. Set with brine up --max.`}
        />
        <Row
          icon="info"
          title="This server"
          sub={
            <span className="font-mono text-[11px]">
              Brine {s.version} · {s.runtime.Backend} {s.runtime.Version}
              {s.runtime.Rootless ? " · rootless" : ""} · data in {s.data_dir} · secrets key in {s.vault.where}
            </span>
          }
        />
      </section>
      {confirm ? (
        <ConfirmSheet
          title="Empty the trash?"
          body={`${plural(trashCount, "session")} and their workspaces (${formatBytes(u.trash)}) are deleted for good, including any work that was never pushed. This cannot be undone.`}
          action={pick.spares && usable.spares ? `Clean up ${formatBytes(chosen)}` : "Empty trash"}
          danger
          onConfirm={() => void clean()}
          onClose={() => setConfirm(false)}
        />
      ) : null}
    </>
  );
}

// ---------------------------------------------------------------- memory

function MemoryTab({ onError }: { onError: (m: string) => void }) {
  const settings = useMemorySettings();
  const on = memoryVisible(settings);
  const { status, reload } = useMemoryStatus(on);
  const { projects } = useFeed();
  const readOnly = useReadOnly();
  const [brief, setBrief] = useState<{ project: string; text: string } | null>(null);
  const [forget, setForget] = useState<{ id: string; name: string } | "all" | null>(null);
  const [forgot, setForgot] = useState<string | null>(null);
  if (!settings) return <div className="card h-40 animate-pulse opacity-60" />;
  const set = (patch: Parameters<typeof api.setMemory>[0]) =>
    void api
      .setMemory(patch)
      .then((s) => memorySwitch.set(memorySettingsOf(s)))
      .catch((e: Error) => onError(e.message));
  const run = (target: { id: string; name: string } | "all") =>
    void api
      .forgetMemories(target === "all" ? { all: true } : { project: target.id })
      .then((r) => {
        setBrief(null);
        reload();
        setForgot(`Forgot ${countMemories(r.forgotten)}.`);
      })
      .catch((e: Error) => onError(e.message));
  return (
    <>
      <p className="sub text-[12.5px]">
        This is Brine's own memory: free, and kept on this computer. With Chip on (Settings → Saltbe account), sessions
        use Chip instead.
      </p>
      <MemorySettingsView
        settings={settings}
        status={status}
        projects={projects.filter((p) => p.name !== AGENT_PROJECT)}
        readOnly={readOnly}
        brief={brief}
        onEnabled={(enabled) => set({ enabled })}
        onBrief={(b) => set({ brief: b })}
        onPreview={(project) =>
          void api
            .memoryBrief(project)
            .then((r) => setBrief({ project, text: r.brief.text }))
            .catch((e: Error) => onError(e.message))
        }
        onForgetProject={setForget}
        onForgetAll={() => setForget("all")}
      />
      {forgot ? (
        <div className="note" role="status">
          <Icon name="check" size={15} />
          <span>{forgot}</span>
        </div>
      ) : null}
      {forget ? (
        <ConfirmSheet
          title={forget === "all" ? "Forget everything?" : `Forget ${forget.name}?`}
          body={forget === "all" ? FORGET_ALL_NOTE : forgetProjectNote(forget.name)}
          action={forget === "all" ? "Forget everything" : "Forget this project"}
          danger
          onConfirm={() => run(forget)}
          onClose={() => setForget(null)}
        />
      ) : null}
    </>
  );
}

// ---------------------------------------------------------------- new commits

const WATCH_INTERVALS = [5, 15, 30, 60, 180, 720, 1440];

function intervalLabel(m: number): string {
  return m < 60 ? `Every ${m} minutes` : m === 60 ? "Every hour" : m === 1440 ? "Once a day" : `Every ${m / 60} hours`;
}

/** The repository watcher (internal/watch). Getting the code is a button on each project. */
function NewCommits({ onError }: { onError: (m: string) => void }) {
  const readOnly = useReadOnly();
  const [c, setC] = useState<WatchSettings | null>(null);
  const [patterns, setPatterns] = useState("");
  const load = useCallback(() => {
    api
      .watch()
      .then((s) => {
        setC(s.config);
        setPatterns(s.config.branches.join(", "));
      })
      .catch(() => {});
  }, []);
  useEffect(() => load(), [load]);
  if (!c) return null;
  const save = (patch: Partial<WatchSettings>) =>
    void api
      .setWatch(patch)
      .then(load)
      .catch((e: Error) => onError(e.message));
  const savePatterns = () => {
    const list = patterns
      .split(/[\s,]+/)
      .map((p) => p.trim())
      .filter(Boolean);
    if (list.join(",") !== c.branches.join(",")) save({ branches: list });
  };
  return (
    <section aria-label="New commits" className="card divide">
      <Row
        icon="branch"
        title="New commits in your projects"
        sub="Brine looks at each project's remote now and then, and marks the projects with new code. For every device."
        right={
          <div className="flex items-center gap-3">
            {c.enabled ? (
              <select
                className="field h-8 w-auto"
                value={c.interval_minutes}
                disabled={readOnly}
                aria-label="How often"
                onChange={(e) => save({ interval_minutes: Number(e.target.value) })}
              >
                {(WATCH_INTERVALS.includes(c.interval_minutes)
                  ? WATCH_INTERVALS
                  : [...WATCH_INTERVALS, c.interval_minutes].sort((a, b) => a - b)
                ).map((m) => (
                  <option key={m} value={m}>
                    {intervalLabel(m)}
                  </option>
                ))}
              </select>
            ) : null}
            <Switch
              on={c.enabled}
              label="New commits in your projects"
              disabled={readOnly}
              onChange={(v) => save({ enabled: v })}
            />
          </div>
        }
      />
      {c.enabled ? (
        <Row
          icon="bell"
          title="Other branches to follow"
          sub="The default branch and your sessions' branches are always followed."
          right={
            <input
              className="field h-8 w-56"
              value={patterns}
              disabled={readOnly}
              placeholder="release/*, hotfix-*"
              aria-label="Branch patterns"
              onChange={(e) => setPatterns(e.target.value)}
              onBlur={savePatterns}
              onKeyDown={(e) => e.key === "Enter" && savePatterns()}
            />
          }
        />
      ) : null}
    </section>
  );
}

// ---------------------------------------------------------------- notifications

function NotificationsTab({ onError }: { onError: (m: string) => void }) {
  const prefs = usePrefs();
  const { sessions } = useFeed();
  const [busy, setBusy] = useState(false);
  const [perm, setPerm] = useState(() => ("Notification" in window ? Notification.permission : "denied"));
  const noPush = pushUnavailable();
  const muted = [...sessions.values()].filter((s) => prefs.mutes.includes(s.id));

  const run = (f: () => Promise<unknown>) => {
    setBusy(true);
    f()
      .catch((e: Error) => onError(e.message))
      .finally(() => {
        setBusy(false);
        if ("Notification" in window) setPerm(Notification.permission);
      });
  };

  return (
    <>
      <ul className="card divide">
        <li>
          <Row
            icon="info"
            title="Count in the tab title"
            sub="Always on: the tab (and the installed app's icon) shows how many sessions and approvals are waiting for you."
          />
        </li>
        <li>
          <Row
            icon="bell"
            title="Sound"
            sub="A soft chime when a session needs you or finishes its turn."
            right={
              <Switch
                on={prefs.sound}
                label="Sound"
                onChange={(v) => {
                  setPrefs({ sound: v });
                  if (v) chime();
                }}
              />
            }
          />
        </li>
        <li>
          <Row
            icon="monitor"
            title="Notifications while Brine is in the background"
            sub={
              perm === "denied"
                ? "Blocked in this browser's site settings. Allow notifications for this address to turn it on."
                : "System notifications while this tab is open but hidden."
            }
            right={
              <Switch
                on={prefs.notify && perm === "granted"}
                label="Background notifications"
                disabled={busy || perm === "denied"}
                onChange={(v) => (v ? run(enableSystemNotifications) : setPrefs({ notify: false }))}
              />
            }
          />
        </li>
        <li>
          <Row
            icon="phone"
            title="Push to this device"
            sub={
              noPush ||
              "Works with Brine closed, like a phone app. Only the session name and a link are sent, end-to-end encrypted; never what is on screen."
            }
            right={
              <Switch
                on={prefs.push}
                label="Push to this device"
                disabled={busy || (!!noPush && !prefs.push)}
                onChange={(v) => run(() => (v ? enablePush(prefs.mutes) : disablePush()))}
              />
            }
          >
            {prefs.push ? (
              <button type="button" className="btn sm" disabled={busy} onClick={() => run(testPush)}>
                <Icon name="bell" size={13} /> Send a test
              </button>
            ) : null}
          </Row>
        </li>
      </ul>

      <NewCommits onError={onError} />

      <section aria-label="Muted sessions">
        <h3 className="h3 mb-2 mt-2">
          Muted sessions <span className="t4 font-mono text-[12px]">{muted.length || ""}</span>
        </h3>
        <ul className="card divide">
          {muted.map((s) => (
            <li key={s.id}>
              <Row
                icon="bell-off"
                title={s.name}
                right={
                  <button type="button" className="btn sm" onClick={() => run(() => setMuted(prefs, s.id, false))}>
                    Unmute
                  </button>
                }
              />
            </li>
          ))}
          {muted.length === 0 ? (
            <li className="sub px-4 py-4">None. Mute a session from its menu to keep it quiet on this device.</li>
          ) : null}
        </ul>
      </section>
    </>
  );
}

// ---------------------------------------------------------------- Saltbe account

function SaltbeTab({ onError }: { onError: (m: string) => void }) {
  const [st, setSt] = useState<SaltbeStatus | null>(null);
  const [me, setMe] = useState<Identity | null>(null);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState(() => new URLSearchParams(location.search).get("saltbe"));
  const waiting = useRef(false);
  const load = useCallback(() => {
    api
      .saltbe()
      .then((s) => {
        // The code was on screen and is gone, without an account: refused or expired.
        if (waiting.current && !s.device && !s.signed_in) setResult("failed");
        waiting.current = !!s.device;
        setSt(s);
      })
      .catch((e: Error) => onError(e.message));
  }, [onError]);
  useEffect(() => {
    load();
    api
      .check()
      .then(setMe)
      .catch(() => {});
  }, [load]);
  useFeedEvent("saltbe.changed", load);

  const signIn = (device = false) => {
    setBusy(true);
    setResult(null);
    api
      .saltbeSignIn(device)
      .then((r) => {
        if (r.url) return window.location.assign(r.url);
        setBusy(false);
        load();
        // A browser may block this one; the code's card has the same link.
        if (r.device) window.open(r.device.url, "_blank", "noopener");
      })
      .catch((e: Error) => {
        onError(e.message);
        setBusy(false);
      });
  };
  const cancel = () => {
    waiting.current = false;
    api
      .saltbeCancel()
      .then(load)
      .catch((e: Error) => onError(e.message));
  };
  const signOut = () => {
    setBusy(true);
    api
      .saltbeSignOut()
      .then(load)
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };

  return (
    <>
      {result === "failed" || result === "cancelled" ? (
        <div className="note">
          <Icon name="info" size={15} />
          <span>{result === "failed" ? "The Saltbe sign-in did not finish. Try again." : "Sign-in cancelled."}</span>
        </div>
      ) : null}
      <section className="card p-5">
        {st?.signed_in && st.profile ? (
          <Row
            icon="user"
            title={st.profile.email}
            sub={`Plan: ${st.profile.plan.replace("_", " ")} · signed in ${ago(st.profile.signed_in)}`}
            right={
              <button type="button" className="btn sm" disabled={busy || me?.read_only} onClick={signOut}>
                Sign out
              </button>
            }
          />
        ) : st?.device ? (
          <div className="flex flex-col items-center gap-3 text-center" role="status">
            <p className="h3">Confirm this code on Saltbe</p>
            <p className="font-mono text-[30px] font-semibold tracking-[0.12em] text-[var(--t1)] select-all">
              {st.device.user_code}
            </p>
            <p className="sub max-w-[440px]">
              Check that Saltbe shows this same code, sign in with Google or GitHub, and allow it. This page continues
              by itself. The code works until{" "}
              {new Date(st.device.expires_at).toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" })}.
            </p>
            <div className="flex flex-wrap justify-center gap-2">
              <a className="btn primary" href={st.device.url} target="_blank" rel="noopener noreferrer">
                <Icon name="ext" size={14} /> Open {new URL(st.device.url).host}
              </a>
              <button type="button" className="btn" onClick={cancel}>
                Cancel
              </button>
            </div>
          </div>
        ) : st?.available ? (
          <div className="flex flex-wrap items-center gap-3">
            <div className="min-w-0 flex-1">
              <p className="h3">Sign in with Saltbe</p>
              <p className="sub">
                {me?.owner
                  ? "Opens Saltbe in this browser, where you choose Google or GitHub, then comes back here."
                  : me?.read_only
                    ? "This device can only watch. Sign in from one that can control Brine."
                    : "Opens Saltbe with a short code to confirm. You choose Google or GitHub there."}
              </p>
              {me?.owner ? (
                <button type="button" className="link mt-1 text-[12px]" disabled={busy} onClick={() => signIn(true)}>
                  Browser on another computer? Use a code
                </button>
              ) : null}
            </div>
            <button
              type="button"
              className="btn primary"
              disabled={busy || !me || me.read_only}
              onClick={() => signIn()}
            >
              <Icon name="user" size={14} /> Sign in with Saltbe
            </button>
          </div>
        ) : (
          <div>
            <p className="h3">Not needed here</p>
            <p className="sub mt-1">A Saltbe account is optional. Nothing on this computer asks for one.</p>
          </div>
        )}
      </section>
      {st && (st.available || st.signed_in) ? (
        <ChipPanel readOnly={!!me?.read_only} onSignIn={() => signIn(!me?.owner)} onError={onError} />
      ) : null}
      {st && (st.available || st.signed_in) ? <SaltbeUnlocks signedIn={st.signed_in} /> : null}
    </>
  );
}

/** What the account is good for today, and what is still to come. Only list what exists as available. */
function SaltbeUnlocks({ signedIn }: { signedIn: boolean }) {
  const item = (icon: IconName, title: string, sub: string, ready: boolean) => (
    <Row
      icon={icon}
      title={title}
      sub={sub}
      right={
        ready ? (
          signedIn ? (
            <Icon name="check" size={16} className="c-green" />
          ) : null
        ) : (
          <span className="chip">Soon</span>
        )
      }
    />
  );
  return (
    <section className="card p-5">
      <p className="h3 mb-2">{signedIn ? "What your account gives you" : "What signing in unlocks"}</p>
      {item("layers", "Your plan in Brine", "Your Saltbe plan shows here, next to your email.", true)}
      {item(
        "phone",
        "Your connected devices",
        "See where Brine is signed in, and disconnect any of them, on your Saltbe account page.",
        true,
      )}
      {item("cloud", "Cloud environment", "Run Brine sessions on Saltbe’s servers instead of this computer.", false)}
      {item("user", "Team", "Invite people to work with you.", false)}
      <p className="sub mt-3 text-[12px]">
        Sessions, projects, chat and access from your phone work without an account.
      </p>
    </section>
  );
}

// ---------------------------------------------------------------- theme

const THEMES: {
  id: Theme;
  name: string;
  sub: string;
  bg: string;
  card: string;
  accent: string;
}[] = [
  { id: "graphite", name: "Graphite", sub: "Default", bg: "#0f0f10", card: "#1c1c1e", accent: "#f4f4f5" },
  { id: "navy", name: "Saltbe Navy", sub: "The brand colours", bg: "#050d1b", card: "#0a1a31", accent: "#ff944a" },
  { id: "light", name: "Light", sub: "Terminal stays dark", bg: "#f4f4f5", card: "#ffffff", accent: "#0f0f10" },
  { id: "oled", name: "OLED black", sub: "True black screens", bg: "#000000", card: "#0d0d0e", accent: "#f4f4f5" },
];

function ThemeTab() {
  const prefs = usePrefs();
  return (
    <>
      <section className="card flex flex-wrap items-center gap-3 p-4">
        <div className="min-w-0 flex-1 basis-60">
          <p className="h3">Language</p>
          <p className="sub mt-0.5 text-[12.5px]">
            Brine's screens on this device. Automatic follows your browser. Messages from the CLIs, the terminal and the
            brine command stay in English.
          </p>
        </div>
        <LanguagePicker />
      </section>

      <section className="card p-4">
        <p className="h3 mb-3">Appearance</p>
        <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
          {THEMES.map((t) => {
            const on = prefs.theme === t.id;
            return (
              <button
                key={t.id}
                type="button"
                aria-pressed={on}
                onClick={() => setPrefs({ theme: t.id })}
                className={cn(
                  "rounded-[var(--r-lg)] border p-2 text-left transition-colors",
                  on
                    ? "border-[var(--t1)] shadow-[0_0_0_3px_rgb(var(--ink)/0.08)]"
                    : "border-[var(--line)] hover:border-[var(--line-2)]",
                )}
              >
                <span className="block h-20 rounded-[10px] p-2" style={{ background: t.bg }}>
                  <span className="flex gap-1.5">
                    <span className="h-1.5 w-8 rounded" style={{ background: t.card }} />
                    <span className="ml-auto h-1.5 w-4 rounded" style={{ background: t.accent }} />
                  </span>
                  <span className="mt-2 grid grid-cols-2 gap-1.5">
                    {[0, 1, 2, 3].map((i) => (
                      <span key={i} className="h-5 rounded" style={{ background: t.card }} />
                    ))}
                  </span>
                </span>
                <span className="mt-2 flex items-center gap-2 px-1">
                  <span
                    className={cn(
                      "size-4 shrink-0 rounded-full border-[1.5px]",
                      on ? "border-[5px] border-[var(--t1)]" : "border-[var(--g-500)]",
                    )}
                  />
                  <span>
                    <span className="block text-[13px] font-medium text-[var(--t1)]">{t.name}</span>
                    <span className="sub block text-[11px]">{t.sub}</span>
                  </span>
                </span>
              </button>
            );
          })}
        </div>
      </section>

      <section className="card p-4">
        <div className="flex flex-wrap items-center gap-3">
          <div className="min-w-0 flex-1">
            <p className="h3">Terminal</p>
            <p className="sub">JetBrains Mono. Applies to every session on this device.</p>
          </div>
          <span className="sub">Font size</span>
          <div className="seg items-center">
            <button
              type="button"
              aria-label="Smaller"
              onClick={() => setPrefs({ termFontSize: Math.max(10, prefs.termFontSize - 1) })}
            >
              −
            </button>
            <span className="cursor-default font-mono text-[var(--t1)]">{prefs.termFontSize} px</span>
            <button
              type="button"
              aria-label="Larger"
              onClick={() => setPrefs({ termFontSize: Math.min(20, prefs.termFontSize + 1) })}
            >
              +
            </button>
          </div>
        </div>
        <pre
          className="mt-4 overflow-hidden rounded-[var(--r-md)] border border-[var(--line)] bg-[var(--term-bg)] p-4 font-mono leading-[1.55] text-[#d6d6d8]"
          style={{ fontSize: prefs.termFontSize }}
        >
          <span className="text-[#4ad4a0]">dev@api-1</span> <span className="text-[#82c5e6]">/work/api</span>{" "}
          <span className="text-[#a78bfa]">(brine/api-1)</span> $ pnpm test{"\n"}
          {"  "}
          <span className="text-[#4ad4a0]">✓</span> src/routes/billing.ts{" "}
          <span className="text-[#6e6e73]">(9 tests) 412ms</span>
          {"\n"}
          {"  "}
          <span className="text-[#f87171]">✗</span> src/routes/invoices.ts{" "}
          <span className="text-[#6e6e73]">(1 failed)</span>
          {"\n"}
          <span className="text-[#ff944a]">*</span> Claude is editing{" "}
          <span className="text-[#82c5e6]">src/routes/invoices.ts</span>…
        </pre>
      </section>
    </>
  );
}

// ---------------------------------------------------------------- updates

function UpdatesTab({ onError }: { onError: (m: string) => void }) {
  const u = useUpdate();
  const [busy, setBusy] = useState(false);
  const [auto, setAuto] = useState<boolean | null>(null);
  useEffect(() => {
    void api
      .settings()
      .then((s) => setAuto(s.auto_update !== false))
      .catch(() => setAuto(null));
  }, []);
  const logRef = useRef<HTMLPreElement>(null);
  useEffect(() => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [u?.lines]);
  if (!u) return <div className="card h-40 animate-pulse opacity-60" />;

  const check = () => {
    setBusy(true);
    updates
      .check()
      .catch((e: Error) => onError(e.message))
      .finally(() => setBusy(false));
  };
  const apply = () => void updates.apply().catch((e: Error) => onError(e.message));
  const showLog = (u.running || u.error || u.restarting) && (u.log?.length ?? 0) > 0;

  return (
    <>
      <section className="card divide">
        <Row
          icon="info"
          title={
            <span className="flex items-center gap-2">
              Brine {u.version}
              {u.current ? (
                <span className="font-mono text-[11.5px] text-[var(--t3)]">{shortCommit(u.current)}</span>
              ) : null}
            </span>
          }
          sub={
            u.updated_from ? (
              <>Updated from {shortCommit(u.updated_from)}.</>
            ) : !u.supported ? (
              whyText(u)
            ) : u.checking ? (
              "Checking…"
            ) : u.check_error ? (
              <span className="text-[var(--wait)]">Could not check: {u.check_error}</span>
            ) : u.available && auto ? (
              u.mode === "release" ? (
                <>Brine {u.latest} is ready and installs on its own at the next check, or now.</>
              ) : (
                <>A new version is ready on {u.branch || "main"} and installs on its own at the next check, or now.</>
              )
            ) : u.available ? (
              u.mode === "release" ? (
                <>Brine {u.latest} is ready.</>
              ) : (
                <>A new version is ready on {u.branch || "main"}.</>
              )
            ) : u.checked_at ? (
              <>Up to date · checked {ago(u.checked_at)}</>
            ) : (
              "Not checked yet."
            )
          }
          right={
            u.supported ? (
              <div className="flex items-center gap-2">
                <button type="button" className="btn" disabled={busy || u.checking || u.running} onClick={check}>
                  <Icon name="refresh" size={14} /> Check now
                </button>
                {u.available || u.running ? (
                  <button type="button" className="btn primary" disabled={u.running} onClick={apply}>
                    <Icon name="arrow-up" size={14} /> {u.running ? "Updating…" : "Update now"}
                  </button>
                ) : null}
              </div>
            ) : null
          }
        >
          {u.available && u.notes?.length && !u.running ? (
            <div>
              <p className="label mb-1.5">What changed</p>
              <ul className="upd-notes">
                {u.notes.map((n, i) => (
                  <li key={i}>{n}</li>
                ))}
              </ul>
            </div>
          ) : null}
        </Row>
        {u.supported && auto !== null ? (
          <Row
            icon="refresh"
            title="Install updates on their own"
            sub={
              auto
                ? "When the check finds a newer Brine, it installs it and restarts. Sessions keep running."
                : "Brine only tells you about a newer version; install it here or with brine update."
            }
            right={
              <Switch
                on={auto}
                label="Install updates on their own"
                onChange={(v) =>
                  void api
                    .setAutoUpdate(v)
                    .then((s) => setAuto(s.auto_update !== false))
                    .catch((e: Error) => onError(e.message))
                }
              />
            }
          />
        ) : null}
      </section>

      {u.running || u.error || u.restarting ? (
        <section className="card p-4">
          <p className="h3 flex items-center gap-2 text-[13.5px]">
            {u.running ? <span className="upd-spin" aria-hidden /> : null}
            {u.error ? "The update failed" : u.restarting ? "Installed · restarting Brine…" : u.step || "Updating…"}
          </p>
          {u.error ? <p className="sub mt-1 text-[var(--danger)]">{u.error}</p> : null}
          {u.running ? (
            <p className="sub mt-1">
              {u.mode === "release"
                ? "Downloading the new version and its session image. It can take a few minutes; you can leave this page."
                : "Building the new version and the session image. The first update can take a few minutes; you can leave this page."}
            </p>
          ) : null}
          {showLog ? (
            <pre ref={logRef} className="upd-log">
              {u.log!.join("\n")}
            </pre>
          ) : null}
        </section>
      ) : null}

      <p className="sub px-1 text-[11.5px]">
        Brine checks every 6 hours. From a terminal: <code className="font-mono">brine update</code>. New sessions use
        the new session image; running ones keep theirs until they restart.
      </p>
    </>
  );
}
