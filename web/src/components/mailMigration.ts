import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { CopyStatus, MailItemStatus, MailStatus, MovePhase } from "../types";
import { useToast } from "./Toasts";

/** Mail runs that are waiting or busy: the views poll fast while there are any. */
export const MAIL_BUSY: MailStatus[] = ["MAIL_QUEUED", "MAIL_PROVISIONING"];

type ChipColor = "default" | "info" | "success" | "error" | "warning";

export const MAIL_STATUS: Record<MailStatus, { label: string; color: ChipColor }> = {
  MAIL_PENDING: { label: "Not started", color: "default" },
  MAIL_QUEUED: { label: "Queued", color: "info" },
  MAIL_PROVISIONING: { label: "Creating mailboxes…", color: "info" },
  MAIL_PROVISIONED: { label: "Mailboxes in CP4", color: "success" },
  MAIL_FAILED: { label: "Mailboxes failed", color: "error" },
};

export const ITEM_STATUS: Record<MailItemStatus, { label: string; color: ChipColor }> = {
  pending: { label: "Not yet", color: "default" },
  created: { label: "In CP4", color: "success" },
  failed: { label: "Failed", color: "error" },
  skipped: { label: "Left out", color: "warning" },
};

export const COPY_BUSY: CopyStatus[] = ["queued", "copying"];

export const COPY_STATUS: Record<CopyStatus, { label: string; color: ChipColor }> = {
  "": { label: "Not copied", color: "default" },
  queued: { label: "Copy queued", color: "info" },
  copying: { label: "Copying…", color: "info" },
  copied: { label: "Copied, counts match", color: "success" },
  differs: { label: "Copied, counts differ", color: "warning" },
  failed: { label: "Copy failed", color: "error" },
};

export const PHASE: Record<MovePhase, { label: string; color: ChipColor }> = {
  "": { label: "", color: "default" },
  PLANNED: { label: "Move planned", color: "info" },
  WAITING: { label: "Move waits", color: "warning" },
  WAITING_DNS: { label: "Waiting for customer DNS", color: "warning" },
  CATCHING_UP: { label: "Switched, catching up", color: "info" },
  MOVED: { label: "Moved", color: "success" },
  ROLLED_BACK: { label: "Back on cPanel", color: "warning" },
  STOPPED: { label: "Move stopped", color: "default" },
};

/** Days since the customer got the records to set, for a move that waits for them (null otherwise). */
export function daysWaiting(phase: MovePhase, actionMailAt: string | null): number | null {
  if (phase !== "WAITING_DNS" || !actionMailAt) return null;
  return Math.floor((Date.now() - new Date(actionMailAt).getTime()) / 86400000);
}

/** From this many days without the customer's change, an operator calls them. */
export const OVERDUE_DAYS = 21;

/** A mutation on one account's move that refreshes the views and says how it went. */
function useMoveAction<T>(fn: (arg: T) => Promise<unknown>, ok: string) {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: fn,
    onSuccess: () => toast("ok", ok),
    onError: (e: Error) => toast("error", e.message),
    // Also after an error: a revert can have done part of its work.
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["mail-accounts"] });
      qc.invalidateQueries({ queryKey: ["mail-account"] });
      qc.invalidateQueries({ queryKey: ["mail-hashes"] });
    },
  });
}

export const useMailSwitchNow = () => useMoveAction((id: number) => api.mailSwitchNow(id), "Switch set to now: it starts within a minute, after its checks");
export const useMailRevert = () =>
  useMoveAction(
    (a: { id: number; notify: boolean }) => api.mailRevert(a.id, a.notify),
    "Reverted to cPanel: the mail that arrived in CP4 since the switch is being copied back",
  );
export const useMailRemind = () => useMoveAction((id: number) => api.mailRemind(id), "Reminder sent");
export const useMailStopWaiting = () =>
  useMoveAction((id: number) => api.mailStopWaiting(id), "Stopped waiting: those domains stay on cPanel (plan the move again to restart)");
export const useMailHandover = () =>
  useMoveAction((id: number) => api.mailHandover(id), "Started: each copied mailbox gets its message; the result shows per mailbox in a minute");
export const useMailOrg = () =>
  useMoveAction((a: { id: number; org: number }) => api.mailOrg(a.id, a.org), "Organisation chosen: create the mailboxes again to use it");
export const useHashLoaded = () => useMoveAction((server: string) => api.mailHashLoaded(server), "Hash file confirmed loaded");

/** Plans accounts' moves and announces them. */
export function useMailPlan() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (a: { ids: number[]; at: string; shortNotice: boolean }) => api.mailPlan(a.ids, a.at, a.shortNotice),
    onSuccess: (r) => {
      const bad = Object.entries(r.problems);
      toast(bad.length ? "error" : "ok", `${r.planned.length} account(s) planned and announced` + (bad.length ? `; ${bad.length} not: ${bad[0][1]}` : ""));
      qc.invalidateQueries({ queryKey: ["mail-accounts"] });
      qc.invalidateQueries({ queryKey: ["mail-account"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** What a hash kind means for the hash file. */
export const HASH_KIND: Record<string, { label: string; ok: boolean; title: string }> = {
  sha512: { label: "SHA-512", ok: true, title: "Goes into the hash file: the customer keeps their password" },
  sha256: { label: "SHA-256", ok: true, title: "Goes into the hash file: the customer keeps their password" },
  md5: { label: "MD5", ok: true, title: "Goes into the hash file (MD5-crypt): the mail server must accept $1$ hashes" },
  locked: { label: "Suspended", ok: false, title: "Login suspended on cPanel: left out of the hash file, so nobody can log in" },
  empty: { label: "No password", ok: false, title: "No password on cPanel: it needs a new one on CP4" },
  missing: { label: "No hash", ok: false, title: "Not in the domain's password file on cPanel: it needs a new password on CP4" },
  other: { label: "Unknown", ok: false, title: "A hash kind the mail server cannot check: it needs a new password on CP4" },
};

/** The accounts of one server with mail on it. */
export function useMailAccounts(server: string | undefined) {
  return useQuery({
    queryKey: ["mail-accounts", server],
    queryFn: () => api.mailAccounts(server!),
    enabled: !!server,
    refetchInterval: (q) => (q.state.data?.accounts.some((a) => MAIL_BUSY.includes(a.mailStatus) || COPY_BUSY.includes(a.copyStatus)) ? 3000 : 30000),
  });
}

/** One account's mail migration. */
export function useMailAccount(id: number | null) {
  return useQuery({
    queryKey: ["mail-account", id],
    queryFn: () => api.mailAccount(id!),
    enabled: id !== null,
    refetchInterval: (q) => (q.state.data && (MAIL_BUSY.includes(q.state.data.mail.status) || COPY_BUSY.includes(q.state.data.mail.copyStatus)) ? 2000 : 15000),
  });
}

/** Queues part 1 for accounts. */
export function useMailProvision() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (ids: number[]) => api.mailProvision(ids),
    onSuccess: (r, ids) => {
      const what = r.dryRun ? "read only (dry run is on: nothing is created in CP4)" : "mailboxes will be created in CP4";
      toast("ok", r.queued ? `${r.queued} account${r.queued === 1 ? "" : "s"} queued: ${what}` : `Already queued (${ids.length})`);
      qc.invalidateQueries({ queryKey: ["mail-accounts"] });
      qc.invalidateQueries({ queryKey: ["mail-account"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** Queues the copy of accounts' mail. */
export function useMailCopy() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (ids: number[]) => api.mailCopy(ids),
    onSuccess: (r, ids) => {
      toast("ok", r.queued ? `Copy of ${r.queued} account${r.queued === 1 ? "" : "s"} queued` : `Already queued (${ids.length})`);
      qc.invalidateQueries({ queryKey: ["mail-accounts"] });
      qc.invalidateQueries({ queryKey: ["mail-account"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** The cPanel server's logins on the mail servers. */
export function useMailSSH(server: string) {
  return useQuery({ queryKey: ["mail-ssh", server], queryFn: () => api.mailSSH(server), refetchInterval: 30000 });
}

/** Tests the cPanel server's logins on the mail servers again. */
export function useMailSSHCheck() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (server: string) => api.mailSSHCheck(server),
    onSuccess: (r, server) => {
      const bad = r.checks.filter((c) => !c.ok).length;
      toast(bad ? "error" : "ok", r.checks.length === 0 ? "Nothing to test yet: no mailboxes in CP4" : bad ? `${bad} of ${r.checks.length} login(s) fail` : `${server} logs in on every mail server`);
      qc.setQueryData(["mail-ssh", server], r);
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** The hash files, per server. */
export function useHashFiles() {
  return useQuery({ queryKey: ["mail-hashes"], queryFn: api.mailHashes, refetchInterval: 30000 });
}

/** Writes a server's hash file again. */
export function useHashFileWrite() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (server: string) => api.mailHashesWrite(server),
    onSuccess: (r) => {
      toast("ok", `Hash file of ${r.server} written: ${r.count} mailbox${r.count === 1 ? "" : "es"}` + (r.leftOut ? `, ${r.leftOut} left out` : ""));
      qc.invalidateQueries({ queryKey: ["mail-hashes"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}
