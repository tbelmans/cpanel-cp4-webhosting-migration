import type { Status } from "../types";

const LABELS: Record<Status, string> = {
  PENDING: "Pending",
  QUEUED: "Queued",
  PROVISIONING: "Provisioning",
  MIGRATING_DATA: "Migrating data",
  VERIFYING: "Verifying",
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
