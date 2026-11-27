import type { Config, DnsEmailPreview, Job, JobDetail, JobList, MailDomain, MailServer, RetryStep, ServerSummary, Stats, Status, VisualResult } from "./types";

export class ApiError extends Error {
  constructor(message: string, public status: number) {
    super(message);
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`/api${path}`, {
    ...init,
    headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}) },
  });
  const text = await res.text();
  let body: unknown = null;
  try {
    body = text ? JSON.parse(text) : null;
  } catch {
    // not JSON — an error page from a proxy
  }
  if (!res.ok) {
    const msg =
      body && typeof body === "object" && "error" in body ? String((body as { error: unknown }).error) : `HTTP ${res.status}`;
    throw new ApiError(msg, res.status);
  }
  return body as T;
}

const post = <T>(path: string, body?: unknown) =>
  // Always a JSON body: the server refuses a POST without application/json
  // (a cross-site form cannot send one).
  request<T>(path, { method: "POST", body: JSON.stringify(body ?? {}) });

/** A text file with the domain of every finished migration, one per line (a download, not JSON). */
export const finishedDomainsUrl = "/api/export/finished-domains.txt";

export interface JobQuery {
  status?: Status[];
  q?: string;
  /** source_server; "-" for jobs without one. */
  server?: string;
  selected?: boolean;
  /** Only removed jobs. */
  removed?: boolean;
  limit?: number;
  offset?: number;
}

export const api = {
  config: () => request<Config>("/config"),
  stats: () => request<Stats>("/stats"),
  jobs: (q: JobQuery) => {
    const p = new URLSearchParams();
    if (q.status?.length) p.set("status", q.status.join(","));
    if (q.q) p.set("q", q.q);
    if (q.server) p.set("server", q.server);
    if (q.selected !== undefined) p.set("selected", q.selected ? "1" : "0");
    if (q.removed) p.set("removed", "1");
    if (q.limit) p.set("limit", String(q.limit));
    if (q.offset) p.set("offset", String(q.offset));
    const s = p.toString();
    return request<JobList>(`/jobs${s ? `?${s}` : ""}`);
  },
  servers: () => request<{ servers: ServerSummary[] }>("/servers"),
  /** Select by ids, or every job on a server (optionally only these statuses). */
  select: (body: { selected: boolean; ids?: number[]; server?: string; statuses?: Status[] }) =>
    post<{ changed: number }>("/jobs/select", body),
  /** Take jobs off the list (removed: true) or put them back. */
  remove: (ids: number[], removed: boolean) => post<{ changed: number; skipped: number }>("/jobs/remove", { ids, removed }),
  /** Turn "update DNS" off (skip: true) or back on for jobs. */
  skipDns: (ids: number[], skip: boolean) => post<{ changed: number }>("/jobs/skip-dns", { ids, skip }),
  dnsEmailPreview: (id: number, to: string, lang: string) => {
    const p = new URLSearchParams();
    if (to) p.set("to", to);
    if (lang) p.set("lang", lang);
    return request<DnsEmailPreview>(`/jobs/${id}/dns-email?${p.toString()}`);
  },
  sendDnsEmail: (id: number, to: string, language: string) =>
    post<{ job: Job; sentTo: string; ticket: string; ticketCreated: boolean }>(`/jobs/${id}/dns-email`, { to, language }),
  migratedEmailPreview: (id: number, to: string, lang: string) => {
    const p = new URLSearchParams();
    if (to) p.set("to", to);
    if (lang) p.set("lang", lang);
    return request<DnsEmailPreview>(`/jobs/${id}/migrated-email?${p.toString()}`);
  },
  sendMigratedEmail: (id: number, to: string, language: string) =>
    post<{ job: Job; sentTo: string; ticket: string; ticketCreated: boolean }>(`/jobs/${id}/migrated-email`, { to, language }),
  setAutoMigratedMail: (enabled: boolean) => post<{ autoMigratedMail: boolean }>("/settings/auto-migrated-mail", { enabled }),
  setAutoRepair: (enabled: boolean) => post<{ autoRepair: boolean }>("/settings/auto-repair", { enabled }),
  /** Sends a job that failed verification to the AI repair. */
  aiRepair: (id: number) => post<{ job: Job }>(`/jobs/${id}/retry`, { step: "REPAIR" }),
  /** The cPanel servers with the totals of their last mailbox scan. */
  mailServers: () => request<{ servers: MailServer[] }>("/mail"),
  /** One server's mail domains from its last scan. */
  mailDomains: (server: string) => request<{ server: string; domains: MailDomain[] }>(`/mail/domains?server=${encodeURIComponent(server)}`),
  /** Start a mailbox scan of one server, or of all without a name. It only reads on the servers. */
  mailScan: (server?: string) => post<{ started: string[] }>("/mail/scan", server ? { server } : {}),
  /** Puts back the files the AI repair changed. */
  aiUndo: (id: number) => post<{ restored: number; job: Job }>(`/jobs/${id}/ai-undo`),
  job: (id: number) => request<JobDetail>(`/jobs/${id}`),
  discover: () =>
    post<{ found: number; inserted: number; updated: number; removed: number; inactiveKept: number; restored: number; excluded: number }>("/discover"),
  runBatch: (body: { limit?: number; ids?: number[] }) => post<{ queued: number }>("/queue/run", body),
  setDryRun: (enabled: boolean) => post<{ dryRun: boolean }>("/settings/dry-run", { enabled }),
  setAutoDns: (enabled: boolean) => post<{ autoDns: boolean }>("/settings/auto-dns", { enabled }),
  pause: () => post<{ paused: boolean }>("/queue/pause"),
  resume: () => post<{ paused: boolean }>("/queue/resume"),
  retry: (id: number, step?: RetryStep) => post<{ job: Job }>(`/jobs/${id}/retry`, step ? { step } : {}),
  /** Queue every FAILED job on a server again, each from the step it failed in. */
  retryFailed: (server: string) => post<{ queued: number; skipped: number }>("/jobs/retry-failed", { server }),
  /** Give up on a job that cannot be finished; no retry takes it afterwards. */
  close: (id: number, reason: string) => post<{ job: Job }>(`/jobs/${id}/close`, { reason }),
  /** Make a closed job an ordinary failed one again. */
  reopen: (id: number) => post<{ job: Job }>(`/jobs/${id}/reopen`),
  approve: (id: number) => post<{ job: Job }>(`/jobs/${id}/approve`),
  dnsDone: (id: number) => post<{ job: Job }>(`/jobs/${id}/dns-done`),
  /** Point the domain at CP4 in the CP4 zone now (Xenius nameservers only). */
  dnsUpdate: (id: number) => post<{ job: Job }>(`/jobs/${id}/dns-update`),
  dnsInstructions: (id: number) => request<{ text: string }>(`/jobs/${id}/dns-instructions`),
  /** The visual check of a job (screenshots); no pages when it has not run. */
  screens: (id: number) => request<VisualResult>(`/jobs/${id}/screens`),
};
