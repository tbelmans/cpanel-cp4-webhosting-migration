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
  DNS_UPDATED: "Done, DNS changed",
  DNS_MANUAL_REQUIRED: "DNS manual",
  COMPLETED_NO_DNS: "Done, DNS untouched",
  FAILED: "Failed",
  CLOSED_FAILED: "Closed as failed",
};

export const statusLabel = (s: Status) => LABELS[s] ?? s;

/** What a status means where the label alone can be misread. */
const TITLES: Partial<Record<Status, string>> = {
  DNS_UPDATED:
    "Migration finished and the records were changed to point at CP4: by cpmigrate in the CP4 zone, or by the customer and seen by the DNS check. Resolvers can still return the old address until the records' TTL runs out.",
  DNS_MANUAL_REQUIRED: "Migration finished on CP4; the customer (or an operator) still has to change the DNS records.",
  COMPLETED_NO_DNS: "Migration finished on CP4; DNS was left alone on purpose.",
};

export function StatusBadge({ status }: { status: Status }) {
  return (
    <span className={`badge st-${status.toLowerCase()}`} title={TITLES[status]}>
      {statusLabel(status)}
    </span>
  );
}

/**
 * The status with, under it, whether the customer has been mailed: the DNS
 * instructions while the customer still has to change DNS, the "migration
 * finished" mail once the site is live.
 */
export function JobStatus({ job }: { job: Job }) {
  let mail: { sent: string | null; to: string; what: string; extra?: string; more?: string } | null = null;
  if (job.status === "DNS_MANUAL_REQUIRED" && job.isXeniusNs === false) {
    mail = { sent: job.dnsEmailSentAt, to: job.dnsEmailTo, what: "DNS mail", extra: job.dnsTicketNumber ? `ticket #${job.dnsTicketNumber}` : "",
      more: job.dnsReminders > 0 ? `, ${job.dnsReminders} reminder${job.dnsReminders === 1 ? "" : "s"}` : "",
    };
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
            {mail.more}
          </div>
        ) : (
          <div className="mail-note warn-text" title={["The customer has not been mailed yet", mail.extra && `${mail.extra} is open`].filter(Boolean).join(" · ")}>
            ✗ {mail.what} not sent
          </div>
        ))}
    </div>
  );
}
