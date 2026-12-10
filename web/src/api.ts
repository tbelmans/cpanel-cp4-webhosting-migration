import type { Config, DiskOverview, DnsEmailPreview, HashFileInfo, Job, JobDetail, JobList, MailAccount, MailAccountDetail, MailDomain, MailPreview, MailServer, MailSSHState, RetryStep, ServerSummary, Stats, Status, VisualResult } from "./types";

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
  /** Only accounts with more sites than a CP4 project holds. */
  manySites?: boolean;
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
    if (q.manySites) p.set("many_sites", "1");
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
  dnsEmailPreview: (id: number, to: string, lang: string, reminder = false) => {
    const p = new URLSearchParams();
    if (to) p.set("to", to);
    if (lang) p.set("lang", lang);
    if (reminder) p.set("reminder", "1");
    return request<DnsEmailPreview>(`/jobs/${id}/dns-email?${p.toString()}`);
  },
  /** The DNS instructions, or with reminder a reminder of them (counted as one of the scheduled reminders). */
  sendDnsEmail: (id: number, to: string, language: string, reminder = false) =>
    post<{ job: Job; sentTo: string; ticket: string; ticketCreated: boolean }>(`/jobs/${id}/dns-email`, { to, language, reminder }),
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
  /** Disk quota and use of the hosting accounts, in total and per cPanel server. */
  disk: () => request<DiskOverview>("/disk"),
  /** Read quota and use again from one server, or from all without a name. It only reads on the servers. */
  diskScan: (server?: string) => post<{ started: string[] }>("/disk/scan", server ? { server } : {}),
  /** The cPanel servers with the totals of their last mailbox scan. */
  mailServers: () => request<{ servers: MailServer[] }>("/mail"),
  /** One server's mail domains from its last scan. */
  mailDomains: (server: string) => request<{ server: string; domains: MailDomain[] }>(`/mail/domains?server=${encodeURIComponent(server)}`),
  /** The hosting accounts of one server with mail on it, and how far their mail migration is. */
  mailAccounts: (server: string) => request<{ server: string; accounts: MailAccount[] }>(`/mail/accounts?server=${encodeURIComponent(server)}`),
  /** One account's mail migration: mailboxes, forwarders, report and log. */
  mailAccount: (id: number) => request<MailAccountDetail>(`/mail/accounts/${id}`),
  /** Queue part 1 (mailboxes and forwarders in CP4, the hash file) for these accounts. */
  mailProvision: (ids: number[]) => post<{ queued: number; dryRun: boolean }>("/mail/provision", { ids }),
  /** Queue the copy of these accounts' mail to the mail servers, with a count on both sides after it. */
  mailCopy: (ids: number[]) => post<{ queued: number }>("/mail/copy", { ids }),
  /** Choose the CP4 organisation for an account's mail (one its mail domains belong to; 0 = the client's). */
  mailOrg: (id: number, org: number) => post<{ id: number; org: number; name: string }>("/mail/org", { id, org }),
  /** Plan the mail move of accounts and mail each customer the announcement. */
  mailPlan: (ids: number[], at: string, shortNotice: boolean) =>
    post<{ planned: number[]; problems: Record<string, string>; at: string }>("/mail/plan", { ids, at, shortNotice }),
  /** Confirm a server's hash file is loaded on the mail server. */
  mailHashLoaded: (server: string) => post<{ server: string; loadedAt: string }>("/mail/hash-loaded", { server }),
  /** Move an account's switch to now (after the same checks). */
  mailSwitchNow: (id: number) => post<{ id: number }>("/mail/switch", { id }),
  /** Put the account's mail back on cPanel, keeping the mailboxes in CP4: what arrived there since the switch is copied back. notify mails the customer. */
  mailRevert: (id: number, notify: boolean) => post<{ id: number }>("/mail/revert", { id, notify }),
  /** Put the message with contacts, calendars and signatures into the account's copied mailboxes now (in the background). */
  mailHandover: (id: number) => post<{ started: boolean }>("/mail/handover", { id }),
  /** Stop waiting for the customer's records: the domains not switched stay on cPanel. */
  mailStopWaiting: (id: number) => post<{ id: number; domains: string[] | null }>("/mail/stop-waiting", { id }),
  /** Send the reminder of the records to set. */
  mailRemind: (id: number) => post<{ id: number }>("/mail/remind", { id }),
  /** One of the move's mails for an account, rendered but not sent. */
  mailPreview: (id: number, mail: "announce" | "action" | "moved" | "handover" | "reverted", lang: string, at?: string) => {
    const p = new URLSearchParams({ mail, lang });
    if (at) p.set("at", at);
    return request<MailPreview>(`/mail/accounts/${id}/preview?${p.toString()}`);
  },
  /** Whether the cPanel server can log in on the mail servers of its accounts' mailboxes (last test). */
  mailSSH: (server: string) => request<MailSSHState>(`/mail/ssh?server=${encodeURIComponent(server)}`),
  /** Test those logins again. */
  mailSSHCheck: (server: string) => post<MailSSHState>("/mail/ssh-check", { server }),
  /** Per server how its hash file was last written (counts, never hashes). */
  mailHashes: () => request<{ servers: HashFileInfo[] }>("/mail/hashes"),
  /** Write a server's hash file again with the hashes as cPanel has them now. */
  mailHashesWrite: (server: string) => post<HashFileInfo>("/mail/hashes", { server }),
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
  retryAllFailed: () => post<{ queued: number; skipped: number }>("/jobs/retry-failed", { all: true }),
  /** Give up on a job that cannot be finished; no retry takes it afterwards. */
  close: (id: number, reason: string) => post<{ job: Job }>(`/jobs/${id}/close`, { reason }),
  /** Make a closed job an ordinary failed one again. */
  reopen: (id: number) => post<{ job: Job }>(`/jobs/${id}/reopen`),
  approve: (id: number) => post<{ job: Job }>(`/jobs/${id}/approve`),
  /** Mark DNS as updated by hand. Without force the server first checks that the domain points at the CP4 server (HTTP 428 when not). */
  dnsDone: (id: number, force = false) => post<{ job: Job }>(`/jobs/${id}/dns-done`, force ? { force } : {}),
  /** Point the domain at CP4 in the CP4 zone now (Xenius nameservers only). */
  dnsUpdate: (id: number) => post<{ job: Job }>(`/jobs/${id}/dns-update`),
  dnsInstructions: (id: number) => request<{ text: string }>(`/jobs/${id}/dns-instructions`),
  /** The visual check of a job (screenshots); no pages when it has not run. */
  screens: (id: number) => request<VisualResult>(`/jobs/${id}/screens`),
};
