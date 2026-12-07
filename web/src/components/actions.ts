import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "../api";
import type { Job, RetryStep, Status } from "../types";

/** A worker may be acting on these: such a job cannot be removed. */
export const BUSY: Status[] = ["QUEUED", "PROVISIONING", "MIGRATING_DATA", "VERIFYING", "REPAIRING"];
import { useToast } from "./Toasts";

/** What an operator may finish as failed: not busy, and not live on CP4. */
export const CLOSABLE: Status[] = ["PENDING", "FAILED", "VERIFICATION_FAILED", "VERIFIED", "DNS_MANUAL_REQUIRED"];

/** Migrated jobs that wait on DNS. */
const DNS_WAITING: Status[] = ["VERIFIED", "COMPLETED_NO_DNS", "DNS_MANUAL_REQUIRED"];

/** Xenius serves the domain's DNS: the records can be changed in CP4 (no mail to the customer). */
export function canUpdateDns(j: Job): boolean {
  return j.isXeniusNs === true && DNS_WAITING.includes(j.status) && !!j.targetServerIp;
}

export function useJobActions() {
  const qc = useQueryClient();
  const toast = useToast();
  const done = (msg: string) => () => {
    toast("ok", msg);
    qc.invalidateQueries();
  };
  const fail = (e: Error) => toast("error", e.message);

  const retry = useMutation({
    mutationFn: (v: { id: number; step?: RetryStep }) => api.retry(v.id, v.step),
    onSuccess: (r) => done(`${r.job.domain}: requeued`)(),
    onError: fail,
  });
  const approve = useMutation({
    mutationFn: (id: number) => api.approve(id),
    onSuccess: (r) => done(`${r.job.domain}: verification approved`)(),
    onError: fail,
  });
  const close = useMutation({
    mutationFn: (v: { id: number; reason: string }) => api.close(v.id, v.reason),
    onSuccess: (r) => done(`${r.job.domain}: closed as failed`)(),
    onError: fail,
  });
  /** Asks for the reason, then closes the job as failed. */
  const confirmClose = (j: Job) => {
    const reason = prompt(
      `Finish ${j.domain} and mark it as failed?\n\nIt will not be retried, also not by “Retry failed”. Nothing in CP4, on the servers or in DNS changes.\n\nReason (for example: domain not registered):`,
    );
    if (reason === null) return;
    if (!reason.trim()) {
      toast("error", "A reason is needed to close a job as failed");
      return;
    }
    close.mutate({ id: j.id, reason: reason.trim() });
  };
  const reopen = useMutation({
    mutationFn: (id: number) => api.reopen(id),
    onSuccess: (r) => done(`${r.job.domain}: reopened as failed`)(),
    onError: fail,
  });
  const dnsDone = useMutation({
    mutationFn: async (id: number) => {
      try {
        return await api.dnsDone(id);
      } catch (e) {
        // The DNS does not point at CP4 (yet): the operator decides.
        if (e instanceof ApiError && e.status === 428 && confirm(`${e.message}\n\nMark it as updated anyway? The customer gets the "migrated" mail.`)) return api.dnsDone(id, true);
        throw e;
      }
    },
    onSuccess: (r) => done(`${r.job.domain}: marked as DNS updated`)(),
    onError: fail,
  });

  const updateDns = useMutation({
    mutationFn: (j: Job) => api.dnsUpdate(j.id),
    onSuccess: (r) => done(`${r.job.domain}: DNS updated in CP4`)(),
    onError: fail,
  });
  /** Asks, then updates the records in CP4. */
  const confirmUpdateDns = (j: Job) => {
    if (confirm(`Point ${j.domain} and www.${j.domain} at ${j.targetServerIp} in the CP4 DNS zone now?\n\nThe site then goes live on CP4 for visitors.`))
      updateDns.mutate(j);
  };

  const remove = useMutation({
    mutationFn: (v: { ids: number[]; removed: boolean; label?: string }) => api.remove(v.ids, v.removed),
    onSuccess: (r, v) => {
      const what = v.label ?? `${r.changed} account(s)`;
      if (r.changed === 0) {
        toast("error", v.removed ? `${what}: not removed (queued or being migrated)` : `${what}: nothing to restore`);
        return;
      }
      done(`${what} ${v.removed ? "removed from the list" : "restored"}${r.skipped ? ` (${r.skipped} skipped: busy)` : ""}`)();
    },
    onError: fail,
  });

  const skipDns = useMutation({
    mutationFn: (v: { ids: number[]; skip: boolean; label?: string }) => api.skipDns(v.ids, v.skip),
    onSuccess: (_r, v) => done(`${v.label ?? "Accounts"}: update DNS ${v.skip ? "off" : "on"}`)(),
    onError: fail,
  });

  const copyInstructions = async (id: number) => {
    try {
      const { text } = await api.dnsInstructions(id);
      await navigator.clipboard.writeText(text);
      toast("ok", "DNS instructions copied to clipboard");
    } catch (e) {
      toast("error", e instanceof Error ? e.message : String(e));
    }
  };

  const aiRepair = useMutation({
    mutationFn: (id: number) => api.aiRepair(id),
    onSuccess: (r) => done(`${r.job.domain}: sent to the AI repair`)(),
    onError: fail,
  });
  const aiUndo = useMutation({
    mutationFn: (id: number) => api.aiUndo(id),
    onSuccess: (r) => done(`${r.job.domain}: ${r.restored} file(s) put back as before the AI repair`)(),
    onError: fail,
  });

  return { close, confirmClose, reopen, retry, approve, dnsDone, remove, skipDns, copyInstructions, updateDns, confirmUpdateDns, aiRepair, aiUndo };
}
