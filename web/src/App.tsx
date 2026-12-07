import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { KpiBar } from "./components/KpiBar";
import { AllJobsView, DnsView, ErrorsView, MigratedView } from "./components/Views";
import { JobDrawer } from "./components/JobDrawer";
import { ServersView } from "./components/ServersView";
import { MailView, type MailTab } from "./components/MailView";
import { MailKpiBar } from "./components/MailKpiBar";
import { ToastProvider } from "./components/Toasts";

/*
 * Two sections that do not lead into each other: the website migration
 * (Webhosting) and the mail migration (Mail). Each has its own header and
 * its own tabs; only the switch at the top goes from one to the other.
 */

const WEB_TABS = [
  { id: "servers", label: "Servers" },
  { id: "all", label: "All jobs" },
  { id: "migrated", label: "Migrated" },
  { id: "errors", label: "Errors & failed checks" },
  { id: "dns", label: "DNS action required" },
] as const;
type WebTab = (typeof WEB_TABS)[number]["id"];

const MAIL_TABS: { id: MailTab; label: string }[] = [
  { id: "domains", label: "Domains" },
  { id: "accounts", label: "Migrate accounts" },
];

/** A tab's counter takes the colour of what it counts. */
const COUNT_TONE: Partial<Record<WebTab, string>> = { errors: "count-bad", dns: "count-warn", migrated: "count-good" };

/**
 * Where the operator is. Webhosting: #errors, #errors/42 (job 42 open).
 * Mail: #mail, #mail/accounts, #mail/accounts/web8 (tab, then server).
 */
type Loc = { section: "web"; tab: WebTab; job: number | null } | { section: "mail"; tab: MailTab; server: string | null };

function readHash(): Loc {
  // A tab's own address (/mail, /errors) opens it too.
  const path = window.location.pathname.replace(/^\//, "");
  if (path && (path === "mail" || WEB_TABS.some((t) => t.id === path))) window.history.replaceState(null, "", "/" + (window.location.hash || "#" + path));
  const [first, second, third] = window.location.hash.replace(/^#/, "").split("/");
  if (first === "mail") {
    const tab = MAIL_TABS.find((t) => t.id === second)?.id ?? "domains";
    const server = third && /^[A-Za-z0-9.-]+$/.test(third) ? third : null;
    return { section: "mail", tab, server };
  }
  const tab = (WEB_TABS.find((x) => x.id === first)?.id ?? "servers") as WebTab;
  const job = second && /^\d+$/.test(second) ? Number(second) : null;
  return { section: "web", tab, job };
}

function hashOf(l: Loc): string {
  if (l.section === "mail") return ["mail", l.tab, l.server].filter(Boolean).join("/");
  return l.job ? `${l.tab}/${l.job}` : l.tab;
}

export default function App() {
  const [loc, setLoc] = useState(readHash);
  useEffect(() => {
    const on = () => setLoc(readHash());
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  const go = useCallback((l: Loc) => {
    window.location.hash = hashOf(l);
  }, []);
  // The switch at the top brings the operator back to where they were in the other section.
  const last = useRef<Record<Loc["section"], string>>({ web: "servers", mail: "mail" });
  last.current[loc.section] = hashOf(loc);

  const config = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: false });
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const counts: Partial<Record<WebTab, number>> = stats.data
    ? {
        servers: stats.data.selectedPending,
        // What the tab lists: live on CP4, with DNS updated or left untouched.
        migrated: stats.data.migrated + stats.data.completedNoDns,
        errors: stats.data.failed + stats.data.verificationFailed,
        dns: stats.data.dnsManual + stats.data.verified,
      }
    : {};

  return (
    <ToastProvider>
      <div className="app">
        <nav className="sections" aria-label="Migration">
          {(
            [
              ["web", "Webhosting"],
              ["mail", "Mail"],
            ] as const
          ).map(([id, label]) => (
            <a key={id} href={"#" + last.current[id]} className={loc.section === id ? "section section-on" : "section"} aria-current={loc.section === id ? "page" : undefined}>
              {label}
            </a>
          ))}
        </nav>

        {loc.section === "web" ? <KpiBar config={config.data} onNavigate={(t) => go({ section: "web", tab: t, job: null })} /> : <MailKpiBar />}
        {config.isError && <div className="inline-error">Could not load config: {(config.error as Error).message}</div>}

        {loc.section === "web" ? (
          <>
            <nav className="tabs" role="tablist" aria-label="Webhosting">
              {WEB_TABS.map((t) => (
                <button
                  key={t.id}
                  role="tab"
                  aria-selected={loc.tab === t.id}
                  className={loc.tab === t.id ? "tab tab-on" : "tab"}
                  onClick={() => go({ section: "web", tab: t.id, job: null })}
                >
                  {t.label}
                  {counts[t.id] ? <span className={`count ${COUNT_TONE[t.id] ?? ""}`}>{counts[t.id]}</span> : null}
                </button>
              ))}
            </nav>
            <WebSection tab={loc.tab} job={loc.job} config={config.data} go={(tab, job) => go({ section: "web", tab, job })} />
          </>
        ) : (
          <>
            <nav className="tabs" role="tablist" aria-label="Mail">
              {MAIL_TABS.map((t) => (
                <button
                  key={t.id}
                  role="tab"
                  aria-selected={loc.tab === t.id}
                  className={loc.tab === t.id ? "tab tab-on" : "tab"}
                  onClick={() => go({ ...loc, tab: t.id })}
                >
                  {t.label}
                </button>
              ))}
            </nav>
            <main>
              <MailView tab={loc.tab} server={loc.server} onServer={(server) => go({ ...loc, server })} />
            </main>
          </>
        )}
      </div>
    </ToastProvider>
  );
}

function WebSection({
  tab,
  job,
  config,
  go,
}: {
  tab: WebTab;
  job: number | null;
  config: Parameters<typeof JobDrawer>[0]["config"];
  go: (tab: WebTab, job: number | null) => void;
}) {
  const open = (id: number) => go(tab, id);
  return (
    <>
      <main>
        {tab === "servers" && <ServersView onOpen={open} />}
        {tab === "all" && <AllJobsView onOpen={open} />}
        {tab === "migrated" && <MigratedView onOpen={open} config={config} />}
        {tab === "errors" && <ErrorsView onOpen={open} />}
        {tab === "dns" && <DnsView onOpen={open} config={config} />}
      </main>
      {job !== null && <JobDrawer id={job} config={config} onClose={() => go(tab, null)} />}
    </>
  );
}
