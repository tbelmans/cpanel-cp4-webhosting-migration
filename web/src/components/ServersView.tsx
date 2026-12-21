import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Job, ServerSummary } from "../types";
import { fmtBytes, fmtDate } from "../format";
import { diskQuota, useDisk } from "./disk";
import { JobsTable, type Column } from "./JobsTable";
import { JobStatus } from "./StatusBadge";
import { useToast } from "./Toasts";
import { BUSY, useJobActions } from "./actions";
import { SiteLinks } from "./SiteLinks";
import { CurrentlyMigrating } from "./CurrentlyMigrating";
import { useHideFinished, withoutFinished } from "./hideFinished";

/** Domains the account serves besides its main one (known after an audit). */
const extraDomains = (j: Job) => (j.report?.sites ?? []).reduce((n, x) => n + (x.domains ?? []).length, 0) - (j.report ? 1 : 0);

type Show = "all" | "selected" | "unselected" | "removed";

/** "" is how the API names accounts whose server is unknown; "-" is how it filters on them. */
const key = (s: string) => (s === "" ? "-" : s);
const label = (s: string) => (s === "" ? "Unknown server" : s);

const CHOSEN_KEY = "cpmigrate.server";

/** The server picked in the list, remembered per browser so a reload keeps it. */
function useChosenServer(): [string | null, (v: string) => void] {
  const [chosen, setChosen] = useState<string | null>(() => {
    try {
      return localStorage.getItem(CHOSEN_KEY);
    } catch {
      return null;
    }
  });
  useEffect(() => {
    if (chosen === null) return;
    try {
      localStorage.setItem(CHOSEN_KEY, chosen);
    } catch {
      /* private window: not remembered */
    }
  }, [chosen]);
  return [chosen, setChosen];
}

export function ServersView({ onOpen }: { onOpen: (id: number) => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers });
  const disk = useDisk();
  const list = servers.data?.servers ?? [];
  const [chosen, setChosen] = useChosenServer();
  const [show, setShow] = useState<Show>("all");
  const [search, setSearch] = useState("");
  // Search every server instead of the one picked above (only while there is a search).
  const [everywhere, setEverywhere] = useState(false);
  const allServers = everywhere && search.trim() !== "";
  const [hideFinished, setHideFinished] = useHideFinished();
  const { remove, skipDns } = useJobActions();
  const config = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: false });
  const autoDns = !!config.data?.autoDns;

  const current: ServerSummary | undefined = list.find((s) => key(s.server) === chosen) ?? list.find((s) => s.total > 0) ?? list[0];

  const bulk = useMutation({
    mutationFn: (v: { server: string; selected: boolean }) =>
      api.select({ server: v.server, selected: v.selected, statuses: v.selected ? ["PENDING"] : undefined }),
    onSuccess: (r, v) => {
      toast("ok", `${r.changed} account(s) ${v.selected ? "selected" : "unselected"}`);
      qc.invalidateQueries();
    },
    onError: (e: Error) => toast("error", e.message),
  });

  const retryFailed = useMutation({
    mutationFn: (server: string) => api.retryFailed(server),
    onSuccess: (r) => {
      toast("ok", `${r.queued} failed job(s) queued again${r.skipped ? `, ${r.skipped} skipped` : ""}`);
      qc.invalidateQueries();
    },
    onError: (e: Error) => toast("error", e.message),
  });

  const columns: Column[] = [
    ...(allServers ? [{ key: "server", header: "Server", className: "nowrap", render: (j: Job) => label(j.sourceServer) }] : []),
    {
      key: "domain",
      header: "Domain",
      render: (j) => (
        <div>
          <div className="strong">
            {j.domain} <SiteLinks job={j} />
          </div>
          <div className="muted small">
            {j.cpanelUser}
            {extraDomains(j) > 0 && (
              <span title={(j.report?.sites ?? []).flatMap((x) => x.domains ?? []).filter((d) => d !== j.domain).join(", ")}> · +{extraDomains(j)} domains</span>
            )}
          </div>
        </div>
      ),
    },
    {
      key: "client",
      header: "Client",
      render: (j) => (
        <div>
          <div>{j.clientName || "—"}</div>
          <div className="muted small">
            #{j.clientId} · {j.clientEmail}
          </div>
        </div>
      ),
    },
    { key: "org", header: "CP4 org", className: "num", render: (j) => j.cp4OrganisationId ?? <span className="warn-text">missing</span> },
    {
      key: "ns",
      header: "Nameservers",
      className: "nowrap",
      render: (j) =>
        j.isXeniusNs === null ? (
          <span className="muted">not checked</span>
        ) : j.isXeniusNs ? (
          <span className="score-good">Xenius</span>
        ) : (
          <span className="warn-text" title={(j.nameservers ?? []).join(", ")}>
            external
          </span>
        ),
    },
    { key: "status", header: "Status", className: "nowrap", render: (j) => <JobStatus job={j} /> },
    {
      key: "dns",
      header: "Update DNS",
      className: "check",
      render: (j) => (
        <input
          type="checkbox"
          aria-label={`Update DNS for ${j.domain}`}
          title={
            !autoDns
              ? "Auto DNS is off: no DNS is updated automatically. Turn Auto DNS on to choose per account."
              : j.skipDns
                ? "DNS is left alone after migrating"
                : "DNS is switched after migrating (Xenius nameservers)"
          }
          checked={autoDns && !j.skipDns}
          disabled={!autoDns || skipDns.isPending || j.status === "DNS_UPDATED"}
          onClick={(e) => e.stopPropagation()}
          onChange={(e) => skipDns.mutate({ ids: [j.id], skip: !e.target.checked, label: j.domain })}
        />
      ),
    },
    {
      key: "notes",
      header: "Audit / notes",
      render: (j) => (
        <span className="small clip" title={j.errorMessage || j.verificationNotes || undefined}>
          {j.errorMessage || j.verificationNotes || "—"}
        </span>
      ),
    },
    { key: "updated", header: "Updated", className: "nowrap", render: (j) => fmtDate(j.updatedAt) },
    {
      key: "remove",
      header: "",
      className: "nowrap",
      render: (j) => (
        <div className="row-actions" onClick={(e) => e.stopPropagation()}>
          {j.removedAt ? (
            <>
            <span className="muted small">{j.removedReason}</span>
            <button className="small-btn" onClick={() => remove.mutate({ ids: [j.id], removed: false, label: j.domain })} disabled={remove.isPending}>
              Restore
            </button>
            </>
          ) : (
            <button
              className="small-btn danger"
              title={BUSY.includes(j.status) ? "Queued or being migrated: cannot be removed" : "Remove from the list"}
              disabled={remove.isPending || BUSY.includes(j.status)}
              onClick={() => confirm(`Remove ${j.domain} from the list? It will not be migrated, and discovery will not add it back.`) && remove.mutate({ ids: [j.id], removed: true, label: j.domain })}
            >
              Remove
            </button>
          )}
        </div>
      ),
    },
  ];

  if (servers.isError) return <div className="inline-error">Could not load servers: {(servers.error as Error).message}</div>;
  if (servers.isLoading) return <div className="muted">Loading…</div>;
  if (list.length === 0) return <div className="muted">No accounts yet. Run “Discover accounts” first.</div>;

  return (
    <div>
      <CurrentlyMigrating onOpen={onOpen} />
      <div className="servers">
        {list.map((s) => {
          const on = current && key(current.server) === key(s.server);
          return (
            <button key={key(s.server)} className={`server ${on ? "server-on" : ""}`} onClick={() => setChosen(key(s.server))}>
              <div className="server-head">
                <span className="server-name">{label(s.server)}</span>
                {!s.configured && <span className="badge badge-err" title="Not in migration.cpanel_servers: its jobs cannot run">not configured</span>}
              </div>
              <div className="server-total">
                {s.migrated}
                <span className="server-of">/{s.total}</span>
              </div>
              <div className="server-label">migrated</div>
              <div className="meter" title={`${s.migrated} migrated of ${s.total}`}>
                <span style={{ width: s.total ? `${(s.migrated / s.total) * 100}%` : 0 }} />
              </div>
              <dl className="server-stats">
                <dt>Selected</dt>
                <dd className="score-good">{s.selected}</dd>
                <dt>Pending</dt>
                <dd>{s.pending}</dd>
                <dt>Errors</dt>
                <dd className={s.errors ? "score-bad" : ""}>{s.errors}</dd>
                <dt>Closed as failed</dt>
                <dd>{s.closed ?? 0}</dd>
                <dt>No CP4 org</dt>
                <dd className={s.missingOrg ? "warn-text" : ""}>{s.missingOrg}</dd>
                {disk.byServer.get(s.server)?.accounts ? (
                  <>
                    <dt className="stat-gap">Quota</dt>
                    <dd className="stat-gap" title={disk.byServer.get(s.server)!.unlimited ? `${disk.byServer.get(s.server)!.unlimited} accounts have no quota` : undefined}>
                      {diskQuota(disk.byServer.get(s.server)!.quotaBytes, disk.byServer.get(s.server)!.unlimited, disk.byServer.get(s.server)!.accounts)}
                    </dd>
                    <dt>In use</dt>
                    <dd>{fmtBytes(disk.byServer.get(s.server)!.usedBytes)}</dd>
                    <dt>Still to migrate</dt>
                    <dd title="What the accounts that are not migrated yet use on this server">{fmtBytes(disk.byServer.get(s.server)!.remainingUsedBytes)}</dd>
                  </>
                ) : null}
              </dl>
            </button>
          );
        })}
      </div>

      {current && (
        <section className="server-detail">
          <div className="server-detail-head">
            <h2>
              {label(current.server)} <span className="muted small">· {current.total} accounts, {current.selected} selected{current.removed ? `, ${current.removed} removed` : ""}</span>
            </h2>
            <div className="row-actions">
              <button
                className="primary"
                disabled={bulk.isPending || current.pending === current.selectedPending}
                onClick={() => bulk.mutate({ server: key(current.server), selected: true })}
                title="Selects every PENDING account on this server"
              >
                Select all pending ({current.pending - current.selectedPending})
              </button>
              <button
                disabled={bulk.isPending || current.selected === 0}
                onClick={() => {
                  if (confirm(`Unselect all ${current.selected} selected account(s) on ${label(current.server)}?`))
                    bulk.mutate({ server: key(current.server), selected: false });
                }}
              >
                Clear selection
              </button>
              <button
                disabled={retryFailed.isPending || !current.failed}
                onClick={() => {
                  if (confirm(`Retry all ${current.failed} failed job(s) on ${label(current.server)}? Each continues from the step it failed in.`))
                    retryFailed.mutate(key(current.server));
                }}
                title="Queues every FAILED job on this server again, from the step it failed in. Jobs without a CP4 organisation failed verifications and jobs closed as failed are left alone."
              >
                Retry failed ({current.failed ?? 0})
              </button>
            </div>
          </div>
          <div className="filters">
            <input type="search" placeholder="Search domain, client or cPanel user…" value={search} onChange={(e) => setSearch(e.target.value)} />
            <label className="toggle filters-toggle" title="Search the accounts of every server, not only this one">
              <input type="checkbox" checked={everywhere} onChange={(e) => setEverywhere(e.target.checked)} />
              All servers
            </label>
            <div className="chips">
              {(["all", "selected", "unselected", "removed"] as Show[]).map((v) => (
                <button key={v} className={`chip ${show === v ? "chip-on" : ""}`} onClick={() => setShow(v)}>
                  {v === "all" ? "All" : v === "selected" ? "Selected" : v === "unselected" ? "Not selected" : `Removed (${current.removed})`}
                </button>
              ))}
              <label className="toggle filters-toggle" title="Leave out accounts that are live on CP4 (DNS updated or left alone) or closed as failed">
              <input type="checkbox" checked={hideFinished} onChange={(e) => setHideFinished(e.target.checked)} />
                Hide finished ({current.migrated + (current.closed ?? 0)})
              </label>
            </div>
          </div>
          <p className="muted small">
            Tick the accounts that may be migrated. “Run batch” only queues selected accounts that are still pending.
          </p>
          <JobsTable
            statuses={withoutFinished([], hideFinished && show !== "removed")}
            search={search.trim()}
            server={allServers ? undefined : key(current.server)}
            selected={show === "selected" ? true : show === "unselected" ? false : undefined}
            removed={show === "removed"}
            selectable={show !== "removed"}
            columns={columns}
            onOpen={onOpen}
            empty="No accounts match."
          />
        </section>
      )}
    </div>
  );
}
