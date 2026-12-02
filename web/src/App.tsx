import { useCallback, useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { KpiBar } from "./components/KpiBar";
import { AllJobsView, DnsView, ErrorsView, MigratedView } from "./components/Views";
import { JobDrawer } from "./components/JobDrawer";
import { ServersView } from "./components/ServersView";
import { MailView } from "./components/MailView";
import { MailKpiBar } from "./components/MailKpiBar";
import { ToastProvider } from "./components/Toasts";

const TABS = [
  { id: "servers", label: "Servers" },
  { id: "all", label: "All jobs" },
  { id: "migrated", label: "Migrated" },
  { id: "errors", label: "Errors & failed checks" },
  { id: "dns", label: "DNS action required" },
  { id: "mail", label: "Mail" },
] as const;
type TabId = (typeof TABS)[number]["id"];

/** A tab's counter takes the colour of what it counts. */
const COUNT_TONE: Partial<Record<TabId, string>> = { errors: "count-bad", dns: "count-warn", migrated: "count-good" };

/** The hash holds the tab and, optionally, the open job: #errors/42. A tab's own address (/mail) opens it too. */
function readHash(): { tab: TabId; job: number | null } {
  const byPath = TABS.find((x) => window.location.pathname === "/" + x.id);
  if (byPath) window.history.replaceState(null, "", "/" + (window.location.hash || "#" + byPath.id));
  const [t, j] = window.location.hash.replace(/^#/, "").split("/");
  const tab = (TABS.find((x) => x.id === t)?.id ?? "servers") as TabId;
  const job = j && /^\d+$/.test(j) ? Number(j) : null;
  return { tab, job };
}

export default function App() {
  const [{ tab, job }, setState] = useState(readHash);
  useEffect(() => {
    const on = () => setState(readHash());
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  const go = useCallback((t: TabId, j: number | null) => {
    window.location.hash = j ? `${t}/${j}` : t;
  }, []);

  const config = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: false });
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const counts: Partial<Record<TabId, number>> = stats.data
    ? {
        servers: stats.data.selectedPending,
        // What the tab lists: live on CP4, with DNS updated or left untouched.
        migrated: stats.data.migrated + stats.data.completedNoDns,
        errors: stats.data.failed + stats.data.verificationFailed,
        dns: stats.data.dnsManual + stats.data.verified,
      }
    : {};
  const open = (id: number) => go(tab, id);

  return (
    <ToastProvider>
      <div className="app">
        {/* The Mail page has its own numbers in the header; the others show the migration's. */}
        {tab === "mail" ? <MailKpiBar /> : <KpiBar config={config.data} onNavigate={(t) => go(t, null)} />}
        {config.isError && <div className="inline-error">Could not load config: {(config.error as Error).message}</div>}
        <nav className="tabs" role="tablist">
          {TABS.map((t) => (
            <button key={t.id} role="tab" aria-selected={tab === t.id} className={tab === t.id ? "tab tab-on" : "tab"} onClick={() => go(t.id, null)}>
              {t.label}
              {counts[t.id] ? <span className={`count ${COUNT_TONE[t.id] ?? ""}`}>{counts[t.id]}</span> : null}
            </button>
          ))}
        </nav>
        <main>
          {tab === "servers" && <ServersView onOpen={open} />}
          {tab === "all" && <AllJobsView onOpen={open} />}
          {tab === "migrated" && <MigratedView onOpen={open} config={config.data} />}
          {tab === "errors" && <ErrorsView onOpen={open} />}
          {tab === "dns" && <DnsView onOpen={open} config={config.data} />}
          {tab === "mail" && <MailView onOpen={open} />}
        </main>
        {job !== null && <JobDrawer id={job} config={config.data} onClose={() => go(tab, null)} />}
      </div>
    </ToastProvider>
  );
}
