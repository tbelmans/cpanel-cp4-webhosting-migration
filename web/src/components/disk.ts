import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { DiskSummary } from "../types";
import { fmtBytes } from "../format";
import { useToast } from "./Toasts";

/** Disk quota and use of the hosting accounts; shared by the header and the server cards. */
export function useDisk() {
  const q = useQuery({
    queryKey: ["disk"],
    queryFn: api.disk,
    // The servers are read again every few hours; what is "still to migrate" moves with the jobs.
    refetchInterval: (query) => (query.state.data?.servers.some((s) => s.scanning) ? 2000 : 30000),
  });
  const byServer = new Map<string, DiskSummary>((q.data?.servers ?? []).map((s) => [s.summary.server, s.summary]));
  return { ...q, byServer, scanning: (q.data?.servers ?? []).some((s) => s.scanning) };
}

/** Reads the numbers again from the servers. */
export function useDiskScan() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: () => api.diskScan(),
    onSuccess: (r) => {
      toast(r.started.length ? "ok" : "error", r.started.length ? `Reading disk use from ${r.started.join(", ")}…` : "The servers are being read already");
      qc.invalidateQueries({ queryKey: ["disk"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
}

/** A quota total: the sum of the accounts that have one, and how many have none. */
export function diskQuota(bytes: number, unlimited: number, accounts: number): string {
  if (accounts === 0) return "—";
  if (unlimited === accounts) return "unlimited";
  return fmtBytes(bytes);
}
