import type { Job, Status } from "../types";
import { fmtDate } from "../format";

const LABELS: Record<Status, string> = {
  PENDING: "Pending",
  QUEUED: "Queued",
  PROVISIONING: "Provisioning",
  MIGRATING_DATA: "Migrating data",
  VERIFYING: "Verifying",
  REPAIRING: "AI repair running",
  VERIFIED: "Verified",
  VERIFICATION_FAILED: "Verification failed",
  DNS_UPDATED: "Live (DNS updated)",
  DNS_MANUAL_REQUIRED: "DNS manual",
  COMPLETED_NO_DNS: "Done, DNS untouched",
  FAILED: "Failed",
  CLOSED_FAILED: "Closed as failed",
};

export const statusLabel = (s: Status) => LABELS[s] ?? s;

export function StatusBadge({ status }: { status: Status }) {
  return <span className={`badge st-${status.toLowerCase()}`}>{statusLabel(status)}</span>;
}

/**
 * The status with, under it, whether the customer has been mailed: the DNS
 * instructions while the customer still has to change DNS, the "migration
 * finished" mail once the site is live.
 */
export function JobStatus({ job }: { job: Job }) {
  let mail: { sent: string | null; to: string; what: string; extra?: string } | null = null;
  if (job.status === "DNS_MANUAL_REQUIRED" && job.isXeniusNs === false) {
    mail = { sent: job.dnsEmailSentAt, to: job.dnsEmailTo, what: "DNS mail", extra: job.dnsTicketNumber ? `ticket #${job.dnsTicketNumber}` : "" };
  } else if (job.status === "DNS_UPDATED") {
    mail = { sent: job.migratedEmailSentAt, to: job.migratedEmailTo, what: "Finished mail" };
  }
  const ai = job.report?.ai;
  const repaired = !!ai && !ai.undone && (ai.changes?.length ?? 0) > 0;
  return (
    <div className="job-status">
      <StatusBadge status={job.status} />
      {repaired && (
        <div className="mail-note" title={`The AI repair changed ${ai.changes!.length} file(s) on CP4: ${ai.changes!.map((c) => c.path).join(", ")}`}>
          ✎ repaired by AI
        </div>
      )}
      {mail &&
        (mail.sent ? (
          <div className="mail-note score-good" title={[`Sent to ${mail.to}`, mail.extra].filter(Boolean).join(" · ")}>
            ✓ {mail.what} sent {fmtDate(mail.sent)}
          </div>
        ) : (
          <div className="mail-note warn-text" title={["The customer has not been mailed yet", mail.extra && `${mail.extra} is open`].filter(Boolean).join(" · ")}>
            ✗ {mail.what} not sent
          </div>
        ))}
    </div>
  );
}
