import { useEffect, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import type { Config, Job } from "../types";
import { demoHref, fmtDate, fmtScore } from "../format";
import { SiteLinks } from "./SiteLinks";
import { DnsEmailDialog, canMailDns, canMailMigrated } from "./DnsEmailDialog";
import { StatusBadge } from "./StatusBadge";
import { ClientCell, DiffPre } from "./Views";
import { BUSY, CLOSABLE, canUpdateDns, useJobActions } from "./actions";
import { Screenshots } from "./Screenshots";
import { AccountReportView } from "./AccountReport";

export function JobDrawer({ id, config, onClose }: { id: number; config: Config | undefined; onClose: () => void }) {
  const q = useQuery({ queryKey: ["job", id], queryFn: () => api.job(id) });

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  const job = q.data?.job;
  return (
    <div className="drawer-backdrop" onClick={onClose}>
      <aside className="drawer" onClick={(e) => e.stopPropagation()} aria-label="Job detail">
        <header className="drawer-head">
          <div>
            <h2>{job?.domain ?? `Job #${id}`}</h2>
            {job && <StatusBadge status={job.status} />}
            {job && <SiteLinks job={job} labels />}
          </div>
          <button className="link close" onClick={onClose} aria-label="Close">
            ×
          </button>
        </header>
        {q.isError && <div className="inline-error">{(q.error as Error).message}</div>}
        {q.isLoading && <p className="muted">Loading…</p>}
        {job && <Detail job={job} config={config} />}
        {q.data && (
          <section>
            <h3>Event log</h3>
            <ol className="events">
              {q.data.events.length === 0 && <li className="muted">No events yet.</li>}
              {q.data.events.map((e) => (
                <li key={e.id} className={`ev ev-${e.level}`}>
                  <span className="ev-time">{fmtDate(e.createdAt)}</span>
                  <span className="ev-step">{e.step}</span>
                  <span className="ev-msg">{e.message}</span>
                </li>
              ))}
            </ol>
          </section>
        )}
      </aside>
    </div>
  );
}

function Detail({ job, config }: { job: Job; config: Config | undefined }) {
  const { close, confirmClose, reopen, retry, approve, dnsDone, remove, skipDns, copyInstructions, updateDns, confirmUpdateDns, aiRepair, aiUndo } =
    useJobActions();
  const ai = job.report?.ai;
  const aiChanges = ai && !ai.undone ? (ai.changes ?? []) : [];
  const live = job.status === "DNS_UPDATED";
  const [mailing, setMailing] = useState(false);
  const [mailingDone, setMailingDone] = useState(false);
  const score = fmtScore(job.diffScore);
  const panel = config?.cp4PanelUrl?.replace(/\/$/, "");
  const rows: [string, ReactNode][] = [
    ["Job / hosting", `#${job.id} / hosting ${job.hostingId}`],
    ["Client", <ClientCell job={job} />],
    ["Source", `${job.cpanelUser}@${job.sourceServer}`],
    ["CP4 organisation", job.cp4OrganisationId ?? <span className="warn-text">missing</span>],
    [
      "CP4 project",
      job.cp4ProjectId ? (
        panel ? (
          <a href={`${panel}/apps/${job.cp4ProjectId}`} target="_blank" rel="noreferrer">
            #{job.cp4ProjectId}
          </a>
        ) : (
          `#${job.cp4ProjectId}`
        )
      ) : (
        "—"
      ),
    ],
    ["CP4 website component", job.cp4WebsiteId ?? "—"],
    [
      "Demo URL",
      job.cp4DemoUrl ? (
        <a href={demoHref(job.cp4DemoUrl)} target="_blank" rel="noreferrer">
          {job.cp4DemoUrl}
        </a>
      ) : (
        "—"
      ),
    ],
    ["Target IP", <span className="mono">{job.targetServerIp || "—"}</span>],
    [
      "Nameservers",
      job.nameservers?.length ? (
        <span className="mono small">
          {job.nameservers.join(", ")} {job.isXeniusNs === true ? "(Xenius)" : job.isXeniusNs === false ? "(external)" : ""}
        </span>
      ) : (
        "—"
      ),
    ],
    ["Diff score", <span className={score.cls}>{score.text}</span>],
    [
      "DNS email",
      job.dnsEmailSentAt
        ? `sent ${fmtDate(job.dnsEmailSentAt)} to ${job.dnsEmailTo}` +
          (job.dnsReminders > 0 ? `; ${job.dnsReminders} reminder${job.dnsReminders === 1 ? "" : "s"}, last ${fmtDate(job.dnsReminderAt)}` : "")
        : job.isXeniusNs === false
          ? "not sent"
          : "—",
    ],
    ["DNS ticket", job.dnsTicketNumber ? `#${job.dnsTicketNumber}` : "—"],
    [
      "Migrated email",
      job.migratedEmailSentAt ? `sent ${fmtDate(job.migratedEmailSentAt)} to ${job.migratedEmailTo}` : job.status === "DNS_UPDATED" ? "not sent" : "—",
    ],
    [
      "Update DNS",
      <label className="toggle">
        <input
          type="checkbox"
          checked={!!config?.autoDns && !job.skipDns}
          disabled={!config?.autoDns || skipDns.isPending || job.status === "DNS_UPDATED"}
          onChange={(e) => skipDns.mutate({ ids: [job.id], skip: !e.target.checked, label: job.domain })}
        />
        {!config?.autoDns
          ? "off: Auto DNS is off" + (job.skipDns ? " (and off for this account)" : "")
          : job.skipDns
            ? "off: DNS is left alone after migrating"
            : "on"}
      </label>,
    ],
    ["Attempts", job.attempts],
    ["Created / updated", `${fmtDate(job.createdAt)} / ${fmtDate(job.updatedAt)}`],
    ["Completed", fmtDate(job.completedAt)],
  ];
  return (
    <>
      <dl className="detail">
        {rows.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      {ai && ai.runs > 0 && (
        <section className="ai-box">
          <h3>AI repair</h3>
          {ai.cause && <p>{ai.cause}</p>}
          {!ai.cause && ai.summary && <p>{ai.summary}</p>}
          {ai.category === "platform" && <p className="warn-text">CP4 cannot run this site as it is: its files are not the problem.</p>}
          {ai.category === "source" && <p className="warn-text">The site is broken on the cPanel server as well.</p>}
          {ai.undone && <p className="warn-text">An operator undid its changes: the copy on CP4 is as the migration left it.</p>}
          {aiChanges.length > 0 && (
            <>
              <div className="strong">Changed on CP4</div>
              <ul>
                {aiChanges.map((c) => (
                  <li key={c.path}>
                    <span className="mono">{c.path}</span> ({c.created ? "new file" : `${c.lines} line(s), original kept as .pre-ai`}): {c.reason}
                  </li>
                ))}
              </ul>
            </>
          )}
          {(ai.needsHuman?.length ?? 0) > 0 && (
            <>
              <div className="strong">For a person</div>
              <ul>
                {ai.needsHuman!.map((n) => (
                  <li key={n}>{n}</li>
                ))}
              </ul>
            </>
          )}
          {ai.cause && ai.summary && ai.summary !== ai.cause && <p className="muted">{ai.summary}</p>}
          <div className="ai-meta">
            {ai.runs} run(s){ai.ranAt ? `, last ${fmtDate(ai.ranAt)}` : ""}
            {ai.model ? `, ${ai.model}` : ""}, {ai.inputTokens.toLocaleString()} input and {ai.outputTokens.toLocaleString()} output tokens
            {ai.stopped ? `; the last run ended early (${ai.stopped})` : ""}
          </div>
        </section>
      )}
      {mailing && <DnsEmailDialog job={job} onClose={() => setMailing(false)} />}
      {mailingDone && <DnsEmailDialog kind="migrated" job={job} onClose={() => setMailingDone(false)} />}
      <div className="drawer-actions">
        {canMailDns(job) && (
          <button className="primary" onClick={() => setMailing(true)}>
            {job.dnsEmailSentAt ? "Email DNS instructions again" : "Email DNS instructions"}
          </button>
        )}
        {canMailMigrated(job) && (
          <button className={job.migratedEmailSentAt ? "" : "primary"} onClick={() => setMailingDone(true)}>
            {job.migratedEmailSentAt ? "Email “migration finished” again" : "Email “migration finished”"}
          </button>
        )}
        {(job.status === "FAILED" || job.status === "VERIFICATION_FAILED") && job.failedStep && job.failedStep !== "DISCOVER" && (
          <button onClick={() => retry.mutate({ id: job.id, step: job.failedStep as "PROVISION" })} disabled={retry.isPending}>
            Retry {job.failedStep}
          </button>
        )}
        {job.status === "VERIFICATION_FAILED" && (
          <button
            onClick={() => aiRepair.mutate(job.id)}
            disabled={aiRepair.isPending || !config?.aiReady || !!config?.dryRun}
            title={
              !config?.aiReady
                ? "The AI repair is not configured: set migration.ai.api_key in the config file"
                : config?.dryRun
                  ? "Dry run is on: the AI repair changes files on CP4"
                  : "The AI reads the failing copy on CP4, repairs what the move broke, and verification runs again"
            }
          >
            Repair with AI
          </button>
        )}
        {aiChanges.length > 0 && !BUSY.includes(job.status) && (
          <button
            className="warn"
            disabled={aiUndo.isPending || !!config?.dryRun}
            onClick={() =>
              confirm(
                `Put the ${aiChanges.length} file(s) the AI repair changed for ${job.domain} back as they were?` +
                  (live ? "\n\nThis site is LIVE on CP4: visitors get the unrepaired copy again right away." : ""),
              ) && aiUndo.mutate(job.id)
            }
          >
            Undo AI changes
          </button>
        )}
        {job.status === "VERIFICATION_FAILED" && (
          <button
            className="warn"
            onClick={() => confirm(`Force-approve verification for ${job.domain}?`) && approve.mutate(job.id)}
            disabled={approve.isPending}
          >
            Force approve
          </button>
        )}
        {canUpdateDns(job) && (
          <button
            className="primary"
            disabled={updateDns.isPending || !!config?.dryRun}
            title={config?.dryRun ? "Dry run is on: nothing is changed in CP4" : "Points the domain and www at the CP4 server in the CP4 DNS zone"}
            onClick={() => confirmUpdateDns(job)}
          >
            {updateDns.isPending ? "Updating DNS…" : "Update DNS in CP4"}
          </button>
        )}
        {job.status === "COMPLETED_NO_DNS" && !canUpdateDns(job) && (
          <button
            className="primary"
            disabled={retry.isPending || job.skipDns}
            title={job.skipDns ? "Turn Update DNS on first" : "Runs the DNS step now"}
            onClick={() => retry.mutate({ id: job.id, step: "DNS" })}
          >
            Run DNS step
          </button>
        )}
        {job.status === "VERIFIED" && !canUpdateDns(job) && (
          <button className="primary" onClick={() => retry.mutate({ id: job.id, step: "DNS" })} disabled={retry.isPending}>
            Run DNS step
          </button>
        )}
        {(job.status === "DNS_MANUAL_REQUIRED" || job.status === "VERIFIED" || (job.status === "FAILED" && job.nextStep === "DNS")) && (
          <>
            {job.isXeniusNs !== true && <button onClick={() => copyInstructions(job.id)}>Copy DNS instructions</button>}
            <button
              onClick={() => confirm(`Mark DNS for ${job.domain} as manually updated?`) && dnsDone.mutate(job.id)}
              disabled={dnsDone.isPending}
            >
              Mark DNS updated
            </button>
          </>
        )}
        {!job.removedAt && CLOSABLE.includes(job.status) && (
          <button
            className="danger"
            title="For an account that cannot be finished (domain not registered, …). It is not retried any more."
            onClick={() => confirmClose(job)}
            disabled={close.isPending}
          >
            Finish and mark as failed
          </button>
        )}
        {!job.removedAt && job.status === "CLOSED_FAILED" && (
          <button title="Makes it an ordinary failed job again, which can be retried" onClick={() => reopen.mutate(job.id)} disabled={reopen.isPending}>
            Reopen
          </button>
        )}
        {job.removedAt ? (
          <button onClick={() => remove.mutate({ ids: [job.id], removed: false, label: job.domain })} disabled={remove.isPending}>
            Restore to list
          </button>
        ) : (
          !BUSY.includes(job.status) && (
            <button
              className="danger"
              onClick={() =>
                confirm(`Remove ${job.domain} from the list? It will not be migrated, and discovery will not add it back. Nothing in CP4 or on the server changes.`) &&
                remove.mutate({ ids: [job.id], removed: true, label: job.domain })
              }
              disabled={remove.isPending}
            >
              Remove from list
            </button>
          )
        )}
      </div>
      {job.removedAt && <div className="inline-error">Removed from the list on {fmtDate(job.removedAt)}{job.removedReason ? `: ${job.removedReason}` : ""}.</div>}
      <AccountReportView job={job} />
      {(job.errorCode || job.errorMessage) && (
        <section>
          <h3>{job.status === "CLOSED_FAILED" ? "Closed as failed" : "Error"} {job.failedStep && <span className="muted">in {job.failedStep}</span>}</h3>
          {job.errorCode && <code className="code">{job.errorCode}</code>}
          {job.errorMessage && <pre className="trace">{job.errorMessage}</pre>}
        </section>
      )}
      {job.verificationNotes && (
        <section>
          <h3>Verification notes</h3>
          <pre className="trace">{job.verificationNotes}</pre>
        </section>
      )}
      <Screenshots job={job} />
      {job.diffPreview && (
        <section>
          <h3>HTML diff preview</h3>
          <DiffPre text={job.diffPreview} />
        </section>
      )}
    </>
  );
}
