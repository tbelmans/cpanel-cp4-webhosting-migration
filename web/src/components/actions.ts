import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Job, RetryStep, Status } from "../types";

/** A worker may be acting on these: such a job cannot be removed. */
export const BUSY: Status[] = ["QUEUED", "PROVISIONING", "MIGRATING_DATA", "VERIFYING"];
import { useToast } from "./Toasts";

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
  const dnsDone = useMutation({
    mutationFn: (id: number) => api.dnsDone(id),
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

  return { retry, approve, dnsDone, remove, skipDns, copyInstructions, updateDns, confirmUpdateDns };
}
