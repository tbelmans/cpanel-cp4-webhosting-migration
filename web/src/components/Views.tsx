import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { useToast } from "./Toasts";
import type { Config, Job, RetryStep, Status } from "../types";
import { ALL_STATUSES, RETRY_STEPS } from "../types";
import { demoHref, fmtDate, fmtScore } from "../format";
import { finishedDomainsUrl } from "../api";
import { JobsTable, Stop, type Column } from "./JobsTable";
import { JobStatus, statusLabel } from "./StatusBadge";
import { SiteLinks } from "./SiteLinks";
import { DnsEmailDialog, canMailDns, canMailMigrated } from "./DnsEmailDialog";
import { canUpdateDns, useJobActions } from "./actions";
import { useHideFinished, withoutFinished } from "./hideFinished";
import { ERROR_STATUSES, FINISHED_STATUSES, MAX_SITES, MIGRATED_STATUSES } from "../types";

type Open = (id: number) => void;

const domainCol: Column = {
  key: "domain",
  header: "Domain",
  render: (j) => (
    <div>
      <div className="strong">
        {j.domain} <SiteLinks job={j} />
        {j.sites != null && j.sites > MAX_SITES && (
          <span className="badge badge-err badge-sites" title={`${j.sites} sites on cPanel; a CP4 project holds ${MAX_SITES}. PROVISION stops before creating anything.`}>
            {j.sites} sites
          </span>
        )}
      </div>
      <div className="muted small">{j.cpanelUser}@{j.sourceServer}</div>
    </div>
  ),
};
const statusCol: Column = { key: "status", header: "Status", render: (j) => <JobStatus job={j} /> };
const scoreCol: Column = {
  key: "score",
  header: "Diff score",
  className: "num",
  render: (j) => {
    const s = fmtScore(j.diffScore);
    return <span className={s.cls}>{s.text}</span>;
  },
};

export function AllJobsView({ onOpen }: { onOpen: Open }) {
  const [selected, setSelected] = useState<Status[]>([]);
  const [search, setSearch] = useState("");
  const [manySites, setManySites] = useState(false);
  const [hideFinished, setHideFinished] = useHideFinished();
  const toggle = (s: Status) => setSelected((cur) => (cur.includes(s) ? cur.filter((x) => x !== s) : [...cur, s]));
  // Quick filters: one click selects a group of statuses, a second click clears it.
  const isPreset = (group: Status[]) => selected.length === group.length && group.every((s) => selected.includes(s));
  const preset = (group: Status[]) => {
    if (isPreset(group)) return setSelected([]);
    // Finished jobs cannot be shown while they are hidden.
    if (group.some((s) => FINISHED_STATUSES.includes(s))) setHideFinished(false);
    setSelected(group);
  };
  const columns: Column[] = [
    domainCol,
    { key: "client", header: "Client", render: (j) => <ClientCell job={j} /> },
    { key: "org", header: "CP4 org", className: "num", render: (j) => j.cp4OrganisationId ?? <span className="warn-text">missing</span> },
    statusCol,
    { key: "step", header: "Failed step", render: (j) => j.failedStep || "—" },
    scoreCol,
    { key: "attempts", header: "Attempts", className: "num", render: (j) => j.attempts },
    { key: "updated", header: "Updated", className: "nowrap", render: (j) => fmtDate(j.updatedAt) },
  ];
  return (
    <div>
      <div className="filters">
        <input
          type="search"
          placeholder="Search domain, client or cPanel user…"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
        />
        <div className="chips">
          <span className="muted small">Show</span>
          <button className={`chip ${isPreset(MIGRATED_STATUSES) ? "chip-on" : ""}`} onClick={() => preset(MIGRATED_STATUSES)} title="Migrations that are finished: live on CP4, DNS updated or left alone">
            Finished
          </button>
          <button className={`chip ${isPreset(ERROR_STATUSES) ? "chip-on" : ""}`} onClick={() => preset(ERROR_STATUSES)} title="Migrations that failed a step or did not pass verification">
            With errors
          </button>
          <button className={`chip ${manySites ? "chip-on" : ""}`} onClick={() => setManySites((v) => !v)} title={`Accounts with more than ${MAX_SITES} sites on cPanel: more than a CP4 project holds`}>
            More than {MAX_SITES} sites
          </button>
        </div>
        <div className="chips">
          {ALL_STATUSES.filter((s) => !(hideFinished && FINISHED_STATUSES.includes(s))).map((s) => (
            <button key={s} className={`chip ${selected.includes(s) ? "chip-on" : ""}`} onClick={() => toggle(s)}>
              {statusLabel(s)}
            </button>
          ))}
          {selected.length > 0 && (
            <button className="link" onClick={() => setSelected([])}>
              Clear
            </button>
          )}
          <label className="toggle filters-toggle" title="Leave out jobs that are live on CP4 (DNS updated or left alone)">
            <input
              type="checkbox"
              checked={hideFinished}
              onChange={(e) => {
                setHideFinished(e.target.checked);
                // A finished status left ticked would empty the filter, which means "all".
                if (e.target.checked) setSelected((cur) => cur.filter((x) => !FINISHED_STATUSES.includes(x)));
              }}
            />
            Hide finished
          </label>
        </div>
      </div>
      <JobsTable statuses={withoutFinished(selected, hideFinished)} search={search.trim()} manySites={manySites} columns={columns} onOpen={onOpen} empty="No jobs match. Run a discovery first?" />
    </div>
  );
}

export function MigratedView({ onOpen, config }: { onOpen: Open; config: Config | undefined }) {
  const [mailJob, setMailJob] = useState<Job | null>(null);
  const columns: Column[] = [
    domainCol,
    { key: "client", header: "Client ID", className: "num", render: (j) => j.clientId },
    { key: "org", header: "CP4 org", className: "num", render: (j) => j.cp4OrganisationId ?? "—" },
    {
      key: "project",
      header: "CP4 project",
      render: (j) =>
        j.cp4ProjectId && config?.cp4PanelUrl ? (
          <Stop>
            <a href={`${config.cp4PanelUrl.replace(/\/$/, "")}/apps/${j.cp4ProjectId}`} target="_blank" rel="noreferrer">
              #{j.cp4ProjectId}
            </a>
          </Stop>
        ) : (
          j.cp4ProjectId ?? "—"
        ),
    },
    { key: "ip", header: "Target IP", className: "mono", render: (j) => j.targetServerIp || "—" },
    scoreCol,
    { key: "done", header: "Completed", render: (j) => fmtDate(j.completedAt) },
    {
      key: "actions",
      header: "",
      render: (j) => (
        <Stop>
          {canMailMigrated(j) && (
            <button
              className={j.migratedEmailSentAt ? "" : "primary"}
              onClick={() => setMailJob(j)}
              title={j.migratedEmailSentAt ? `Sent ${fmtDate(j.migratedEmailSentAt)} to ${j.migratedEmailTo}` : "Tell the customer the migration is finished"}
            >
              {j.migratedEmailSentAt ? "Email again" : "Email customer"}
            </button>
          )}
          <a className="btn" href={`https://${j.domain}`} target="_blank" rel="noreferrer">
            Live site
          </a>
          {j.cp4DemoUrl && (
            <a className="btn" href={demoHref(j.cp4DemoUrl)} target="_blank" rel="noreferrer">
              Demo URL
            </a>
          )}
        </Stop>
      ),
    },
  ];
  return (
    <>
      {mailJob && <DnsEmailDialog kind="migrated" job={mailJob} onClose={() => setMailJob(null)} />}
      <div className="view-actions">
        <a className="btn" href={finishedDomainsUrl} download title="A text file with one domain per line: every account that is live on CP4 (DNS updated, or done with DNS untouched)">
          Export domains (.txt)
        </a>
      </div>
      <JobsTable statuses={MIGRATED_STATUSES} columns={columns} onOpen={onOpen} empty="Nothing migrated yet." />
    </>
  );
}

function RetryControl({ job }: { job: Job }) {
  const { retry } = useJobActions();
  const initial: RetryStep = (RETRY_STEPS as string[]).includes(job.failedStep) ? (job.failedStep as RetryStep) : "PROVISION";
  const [step, setStep] = useState<RetryStep>(initial);
  return (
    <span className="retry">
      <select value={step} onChange={(e) => setStep(e.target.value as RetryStep)} aria-label="Step to retry">
        {RETRY_STEPS.map((s) => (
          <option key={s} value={s}>
            {s}
          </option>
        ))}
      </select>
      <button onClick={() => retry.mutate({ id: job.id, step })} disabled={retry.isPending}>
        Retry
      </button>
    </span>
  );
}

export function ErrorsView({ onOpen }: { onOpen: Open }) {
  const { approve, remove } = useJobActions();
  const columns: Column[] = [
    domainCol,
    statusCol,
    { key: "step", header: "Failed step", render: (j) => <span className="strong">{j.failedStep || "—"}</span> },
    {
      key: "error",
      header: "Error",
      className: "wide",
      render: (j) => (
        <Stop>
          <details>
            <summary>
              {j.errorCode && <code className="code">{j.errorCode}</code>} {firstLine(j.errorMessage || j.verificationNotes) || "—"}
            </summary>
            {j.errorMessage && <pre className="trace">{j.errorMessage}</pre>}
            {j.diffPreview && (
              <>
                <div className="muted small">HTML diff preview</div>
                <DiffPre text={j.diffPreview} />
              </>
            )}
          </details>
        </Stop>
      ),
    },
    scoreCol,
    {
      key: "actions",
      header: "",
      render: (j) => (
        <Stop>
          <RetryControl job={j} />
          {j.status === "VERIFICATION_FAILED" && (
            <button
              className="warn"
              disabled={approve.isPending}
              onClick={() => {
                if (confirm(`Force-approve verification for ${j.domain}? The job continues to the DNS step.`)) approve.mutate(j.id);
              }}
            >
              Force approve
            </button>
          )}
          <button
            className="danger"
            disabled={remove.isPending}
            title="Delete this failed migration from the list. It can be restored under Servers, Removed."
            onClick={() => {
              if (
                confirm(
                  `Remove the failed migration of ${j.domain} from the list?\n\n` +
                    "It will not be retried or migrated, and discovery will not add it back. You can restore it in the Servers tab under “Removed”." +
                    (j.cp4ProjectId
                      ? `\n\nThe CP4 project #${j.cp4ProjectId} that was already built for it is NOT deleted: remove that in CP4 if it is no longer needed.`
                      : "\n\nNothing was built in CP4 for it yet."),
                )
              )
                remove.mutate({ ids: [j.id], removed: true, label: j.domain });
            }}
          >
            Remove
          </button>
        </Stop>
      ),
    },
  ];
  return (
    <>
      <RetryAllFailed />
      <JobsTable statuses={ERROR_STATUSES} columns={columns} onOpen={onOpen} empty="No errors. 🎉" />
    </>
  );
}

/** Queues every FAILED job and every failed verification of every server
 * again, each from the step it failed in (a verification runs VERIFY
 * again); the per-server button on the Servers tab does one server's
 * FAILED jobs. */
function RetryAllFailed() {
  const qc = useQueryClient();
  const toast = useToast();
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const failed = (stats.data?.failed ?? 0) + (stats.data?.verificationFailed ?? 0);
  const retry = useMutation({
    mutationFn: api.retryAllFailed,
    onSuccess: (r) => {
      toast("ok", `${r.queued} failed job(s) queued again${r.skipped ? `, ${r.skipped} skipped` : ""}`);
      qc.invalidateQueries();
    },
    onError: (e: Error) => toast("error", e.message),
  });
  return (
    <div className="row-actions retry-all">
      <button
        disabled={retry.isPending || failed === 0}
        onClick={() => {
          if (confirm(`Retry all ${failed} failed job(s) and failed verification(s) on every server? Each continues from the step it failed in; a failed verification is checked again.`)) retry.mutate();
        }}
        title="Queues every FAILED job and every failed verification again, from the step it failed in. Jobs without a CP4 organisation and jobs closed as failed are left alone."
      >
        Retry all failed ({failed})
      </button>
    </div>
  );
}

export function DnsView({ onOpen, config }: { onOpen: Open; config: Config | undefined }) {
  const { dnsDone, retry, copyInstructions, updateDns, confirmUpdateDns } = useJobActions();
  const [mailJob, setMailJob] = useState<Job | null>(null);
  const columns: Column[] = [
    domainCol,
    statusCol,
    {
      key: "ns",
      header: "Current nameservers",
      render: (j) =>
        j.nameservers?.length ? (
          <ul className="plain mono small">
            {j.nameservers.map((n) => (
              <li key={n}>{n}</li>
            ))}
          </ul>
        ) : (
          "—"
        ),
    },
    { key: "ip", header: "Target IP to set", className: "mono", render: (j) => j.targetServerIp || "—" },
    { key: "client", header: "Client contact", render: (j) => <ClientCell job={j} /> },
    {
      key: "actions",
      header: "",
      render: (j) => (
        <Stop>
          {canMailDns(j) && (
            <button className="primary" onClick={() => setMailJob(j)} title={j.dnsEmailSentAt ? `Sent ${fmtDate(j.dnsEmailSentAt)} to ${j.dnsEmailTo}` : "Email the customer what to change"}>
              {j.dnsEmailSentAt ? "Email again" : "Email customer"}
            </button>
          )}
          {canUpdateDns(j) && (
            <button
              className="primary"
              disabled={updateDns.isPending || !!config?.dryRun}
              title={config?.dryRun ? "Dry run is on: nothing is changed in CP4" : "Points the domain and www at the CP4 server in the CP4 DNS zone"}
              onClick={() => confirmUpdateDns(j)}
            >
              Update DNS in CP4
            </button>
          )}
          {j.isXeniusNs !== true && <button onClick={() => copyInstructions(j.id)}>Copy DNS instructions</button>}
          {j.status === "VERIFIED" && !canUpdateDns(j) && (
            <button className="primary" onClick={() => retry.mutate({ id: j.id, step: "DNS" })} disabled={retry.isPending}>
              Run DNS step
            </button>
          )}
          <button
            disabled={dnsDone.isPending}
            onClick={() => {
              if (confirm(`Mark DNS for ${j.domain} as manually updated to ${j.targetServerIp || "the target IP"}?`)) dnsDone.mutate(j.id);
            }}
          >
            Mark DNS updated
          </button>
        </Stop>
      ),
    },
  ];
  return (
    <>
      {mailJob && <DnsEmailDialog job={mailJob} onClose={() => setMailJob(null)} />}
      <JobsTable
        statuses={["DNS_MANUAL_REQUIRED", "VERIFIED"]}
        columns={columns}
        onOpen={onOpen}
        empty="No DNS actions waiting."
      />
    </>
  );
}

export function ClientCell({ job }: { job: Job }) {
  return (
    <div>
      <div>
        {job.clientName || "—"} <span className="muted small">#{job.clientId}</span>
      </div>
      {job.clientEmail && (
        <Stop>
          <a className="small" href={`mailto:${job.clientEmail}`}>
            {job.clientEmail}
          </a>
        </Stop>
      )}
    </div>
  );
}

export function DiffPre({ text }: { text: string }) {
  return (
    <pre className="diff">
      {text.split("\n").map((l, i) => (
        <span key={i} className={l.startsWith("+") ? "add" : l.startsWith("-") ? "del" : l.startsWith("@@") ? "hunk" : ""}>
          {l + "\n"}
        </span>
      ))}
    </pre>
  );
}

function firstLine(s: string): string {
  const l = s.split("\n")[0] ?? "";
  return l.length > 140 ? l.slice(0, 140) + "…" : l;
}
