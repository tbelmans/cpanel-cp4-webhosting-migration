import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { MailServer } from "../types";
import { fmtBytes } from "../format";
import { useToast } from "./Toasts";

/** The cPanel servers with their mailbox totals; shared by the Mail page and its header. */
export function useMailServers() {
  const q = useQuery({
    queryKey: ["mail"],
    queryFn: api.mailServers,
    // Fast while a scan runs, slow otherwise: the numbers only change with a scan.
    refetchInterval: (query) => (query.state.data?.servers.some((s) => s.scanning) ? 2000 : 30000),
  });
  const servers: MailServer[] = q.data?.servers ?? [];
  return { ...q, servers, scanning: servers.filter((s) => s.scanning).map((s) => s.server) };
}

/** Starts a scan of one server, or of all of them without a name. */
export function useMailScan() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (server?: string) => api.mailScan(server),
    onSuccess: (r) => {
      toast(r.started.length ? "ok" : "error", r.started.length ? `Scanning ${r.started.join(", ")}…` : "That scan is running already");
      qc.invalidateQueries({ queryKey: ["mail"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** The quota of a set of mailboxes: the sum of those that have one, plus how many have none. */
export function quotaText(quotaBytes: number, unlimited: number, mailboxes: number): string {
  if (mailboxes === 0) return "—";
  if (unlimited === mailboxes) return unlimited === 1 ? "unlimited" : `unlimited (${unlimited})`;
  return fmtBytes(quotaBytes) + (unlimited > 0 ? ` + ${unlimited} unlimited` : "");
}
