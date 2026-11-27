export type Status =
  | "PENDING"
  | "QUEUED"
  | "PROVISIONING"
  | "MIGRATING_DATA"
  | "VERIFYING"
  | "REPAIRING"
  | "VERIFIED"
  | "VERIFICATION_FAILED"
  | "DNS_UPDATED"
  | "DNS_MANUAL_REQUIRED"
  | "COMPLETED_NO_DNS"
  | "FAILED"
  | "CLOSED_FAILED";

export const ALL_STATUSES: Status[] = [
  "PENDING",
  "QUEUED",
  "PROVISIONING",
  "MIGRATING_DATA",
  "VERIFYING",
  "REPAIRING",
  "VERIFIED",
  "VERIFICATION_FAILED",
  "DNS_UPDATED",
  "DNS_MANUAL_REQUIRED",
  "COMPLETED_NO_DNS",
  "FAILED",
  "CLOSED_FAILED",
];

export type Step = "" | "DISCOVER" | "PROVISION" | "DATA" | "VERIFY" | "DNS" | "REPAIR";
export type RetryStep = "PROVISION" | "DATA" | "VERIFY" | "DNS";
export const RETRY_STEPS: RetryStep[] = ["PROVISION", "DATA", "VERIFY", "DNS"];

export interface Config {
  dryRun: boolean;
  /** migration.target_ssh is set up: needed before dry run can be turned off. */
  targetSshReady: boolean;
  /** The CP4 API projects are built on (production or staging). */
  cp4ApiUrl: string;
  /** migration.smtp is set up. */
  mailReady: boolean;
  /** Test mode: every customer mail goes here instead. */
  mailRedirectTo: string;
  autoDns: boolean;
  /** The "migration finished" mail goes out by itself at DNS_UPDATED. */
  autoMigratedMail: boolean;
  /** migration.ai.api_key is set: the AI repair can run. */
  aiReady: boolean;
  /** A failed verification is followed by the AI repair on its own. */
  autoRepair: boolean;
  aiModel: string;
  xeniusNameservers: string[];
  cp4PanelUrl: string;
  concurrency: number;
}

export interface Stats {
  total: number;
  pending: number;
  queued: number;
  inProgress: number;
  migrated: number;
  verified: number;
  verificationFailed: number;
  failed: number;
  dnsManual: number;
  missingOrg: number;
  /** Selected PENDING jobs: what "Run batch" takes. */
  selectedPending: number;
  /** Migrated, DNS left alone on purpose. */
  completedNoDns: number;
  /** Given up on by an operator; nothing retries these. */
  closedFailed: number;
  paused: boolean;
  running: number;
}

export interface Job {
  id: number;
  hostingId: number;
  domain: string;
  clientId: number;
  clientName: string;
  clientEmail: string;
  cpanelUser: string;
  sourceServer: string;
  cp4OrganisationId: number | null;
  cp4ProjectId: number | null;
  cp4WebsiteId: number | null;
  cp4DemoUrl: string;
  targetServerIp: string;
  status: Status;
  failedStep: Step;
  errorCode: string;
  errorMessage: string;
  nameservers: string[] | null;
  isXeniusNs: boolean | null;
  /** Filled once the account was inspected (audit or PROVISION). */
  report: AccountReport | null;
  diffScore: number | null;
  verificationNotes: string;
  diffPreview: string;
  attempts: number;
  /** Cleared for migration: only selected PENDING jobs are queued. */
  selected: boolean;
  /** Set when taken off the list: hidden, never queued, kept off by discovery. */
  removedAt: string | null;
  /** "removed by an operator" or "no longer active on the legacy platform". */
  removedReason: string;
  /** Leave DNS alone after migrating: the job ends in COMPLETED_NO_DNS. */
  skipDns: boolean;
  /** Contact language on the legacy platform: "NL", "FR", "EN" or "". */
  clientLanguage: string;
  /** When the "change your DNS" mail was last sent, and to whom. */
  dnsEmailSentAt: string | null;
  dnsEmailTo: string;
  /** Help desk ticket opened with that mail: 0 and "" without one. */
  dnsTicketId: number;
  dnsTicketNumber: string;
  /** When the "migration finished" mail was sent, and to whom. */
  migratedEmailSentAt: string | null;
  migratedEmailTo: string;
  createdAt: string;
  updatedAt: string;
  completedAt: string | null;
}

export interface JobEvent {
  id: number;
  jobId: number;
  level: "info" | "warn" | "error";
  step: string;
  message: string;
  createdAt: string;
}

export interface JobList {
  total: number;
  jobs: Job[];
}

export interface JobDetail {
  job: Job;
  events: JobEvent[];
}

export interface ServerSummary {
  /** "" when the account's server is not known. */
  server: string;
  /** In migration.cpanel_servers. */
  configured: boolean;
  total: number;
  selected: number;
  pending: number;
  selectedPending: number;
  inProgress: number;
  migrated: number;
  waiting: number;
  errors: number;
  /** FAILED jobs a retry can get past (not the ones without a CP4 organisation). */
  failed: number;
  missingOrg: number;
  /** CLOSED_FAILED: given up on by an operator. */
  closed: number;
  removed: number;
}

export interface DnsEmailPreview {
  to: string;
  language: string;
  languages: string[];
  subject: string;
  /** The mail as sent, with the logo inlined for the browser. */
  html: string;
  text: string;
  sentAt: string | null;
  sentTo: string;
  mailReady: boolean;
  redirectTo: string;
  /** The help desk is configured: sending also opens a ticket. */
  ticketReady: boolean;
  /** The ticket this account already has, or "". */
  ticketNumber: string;
}

/** Migration done: live on CP4 (DNS switched or deliberately left alone). */
/** Nothing more happens to these: live on CP4, or closed as failed by an operator. */
export const FINISHED_STATUSES: Status[] = ["DNS_UPDATED", "COMPLETED_NO_DNS", "CLOSED_FAILED"];
/** Migrated: live on CP4 (the Migrated tab and the "Finished" filter). */
export const MIGRATED_STATUSES: Status[] = ["DNS_UPDATED", "COMPLETED_NO_DNS"];
/** Waiting for an operator after an error (the Errors tab and the "With errors" filter). */
export const ERROR_STATUSES: Status[] = ["FAILED", "VERIFICATION_FAILED"];

/** One page of the visual check: screenshots of the old server and CP4. */
export interface VisualPage {
  path: string;
  /** 0..1: share of the screen that looks the same. */
  score: number;
  passed: boolean;
  skipped: boolean;
  note?: string;
  source?: string;
  target?: string;
  diff?: string;
}

export interface VisualResult {
  checkedAt?: string;
  threshold?: number;
  width?: number;
  height?: number;
  score?: number;
  passed?: boolean;
  pages: VisualPage[];
}

/** What the account holds besides the main website, and what became of it. */
export interface AccountReport {
  sites: { dir: string; domains: string[] | null; main: boolean; componentId?: number; note?: string }[] | null;
  crons: { schedule: string; command: string; original: string; cronId?: number; status: "planned" | "created" | "failed"; note?: string }[] | null;
  phpSettings: string[] | null;
  memoryLimit: string;
  redirects: string[] | null;
  homeSizeMb: number;
  followUps: string[] | null;
  dnsSwitched: string[] | null;
  /** What the AI repair found and changed; absent when it never ran. */
  ai?: AiRepair;
}

/** Outcome of the AI repair after a failed verification. */
export interface AiRepair {
  runs: number;
  ranAt: string | null;
  cause: string;
  category: "migration" | "platform" | "source" | "unknown" | "";
  summary: string;
  needsHuman: string[] | null;
  /** Files it changed on CP4; each original is next to it as <path>.pre-ai. */
  changes: { path: string; created?: boolean; lines: number; reason: string }[] | null;
  /** Why the last run ended early: limit, refusal, length, context, error. */
  stopped?: string;
  model?: string;
  inputTokens: number;
  outputTokens: number;
  /** An operator put the originals back. */
  undone?: boolean;
}

/** A cPanel server with the totals of its last mailbox scan. */
export interface MailServer {
  server: string;
  /** A scan of this server is running right now. */
  scanning: boolean;
  /** Accounts with at least one mailbox. */
  accounts: number;
  domains: number;
  mailboxes: number;
  /** Mailboxes whose login is suspended. */
  suspended: number;
  /** Mailboxes without a quota. */
  unlimited: number;
  /** Sum of the quotas of the mailboxes that have one. */
  quotaBytes: number;
  usedBytes: number;
  /** Left out of the numbers above: domains with mailboxes here whose MX points elsewhere. */
  elsewhereDomains: number;
  elsewhereMailboxes: number;
  /** null: never scanned. */
  scannedAt: string | null;
  /** Accounts asked for in the last scan, and how many the server gave no answer for. */
  checked: number;
  failed: number;
  /** Why the last scan failed; the totals are then those of the scan before. */
  error: string;
}

/** The mailboxes of one domain of a hosting account. */
export interface MailDomain {
  server: string;
  cpanelUser: string;
  domain: string;
  mailboxes: number;
  suspended: number;
  unlimited: number;
  quotaBytes: number;
  usedBytes: number;
  /** The domain's MX points at this server; false: its mail goes elsewhere and it is not on the list. */
  mxHere: boolean;
  /** Where the domain's mail goes: its MX hosts and their addresses. */
  mx: string;
  scannedAt: string;
  /** The hosting account in the job list; 0 and "" when it is not there (any more). */
  jobId: number;
  jobDomain: string;
  jobStatus: Status | "";
}
