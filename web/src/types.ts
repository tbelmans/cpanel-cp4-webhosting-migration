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
/** How many sites (the website and its virtual hosts) one CP4 project holds. */
export const MAX_SITES = 10;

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
  /** When the next new CP4 project may be built (one per interval keeps xeniuscloud.be under Let's Encrypt's limit); absent when now. */
  nextNewSiteAt?: string;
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
  /** The step the job continues with (after a failure: the one that failed). */
  nextStep: Step | "DONE";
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
  /** Reminders of that mail sent while the customer's DNS is waited for (3, 7 and 14 days after it), and the last one. */
  dnsReminders: number;
  dnsReminderAt: string | null;
  /** Help desk ticket opened with that mail: 0 and "" without one. */
  dnsTicketId: number;
  dnsTicketNumber: string;
  /** Sites (folders with a website) of the account on cPanel, from the account scan; null before it ran. */
  sites: number | null;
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
  /** DNS mail only: reminders sent, the last one, and when the DNS watch sends the next (null: none). */
  reminders?: number;
  reminderAt?: string | null;
  nextReminderAt?: string | null;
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
  sites: { dir: string; domains: string[] | null; main: boolean; componentId?: number; note?: string; removed?: boolean }[] | null;
  crons: { schedule: string; command: string; original: string; cronId?: number; status: "planned" | "created" | "failed"; note?: string }[] | null;
  phpSettings: string[] | null;
  memoryLimit: string;
  redirects: string[] | null;
  homeSizeMb: number;
  followUps: string[] | null;
  dnsSwitched: string[] | null;
  mailClientHosts?: string[];
  /** Names that point at CP4 but have no certificate yet: tried again every 30 minutes for a week; the "migration finished" mail waits for them. */
  noHttps?: string[];
  httpsTriedAt?: string;
  httpsSince?: string;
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
  /** Accounts whose mail domains switched to CP4 (catching up or done), their mailboxes in CP4, and how many of those accounts still get catch-up copies. */
  movedAccounts: number;
  movedMailboxes: number;
  catchingUp: number;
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

/** Disk quota and use of the hosting accounts in the job list, as cPanel counts them (website, databases and mail together). */
export interface DiskSummary {
  server: string;
  /** Accounts the server reported on. */
  accounts: number;
  /** Sum of the quotas of the accounts that have one; `unlimited` counts those without. */
  quotaBytes: number;
  unlimited: number;
  usedBytes: number;
  /** The same for the accounts that are not migrated yet. */
  remainingAccounts: number;
  remainingQuotaBytes: number;
  remainingUnlimited: number;
  remainingUsedBytes: number;
}

export interface DiskOverview {
  total: DiskSummary;
  servers: { summary: DiskSummary; scanning: boolean; scannedAt: string | null; error: string }[];
  /** The oldest of the servers' last readings; null when none was read yet. */
  scannedAt: string | null;
}

/** Mail migration (part 1): mailboxes and forwarders created in CP4, and the hash file per cPanel server. */
export type MailStatus = "MAIL_PENDING" | "MAIL_QUEUED" | "MAIL_PROVISIONING" | "MAIL_PROVISIONED" | "MAIL_FAILED";
/** A mailbox or forwarder: not in CP4 yet, in CP4, refused or failed, or not taken along. */
export type MailItemStatus = "pending" | "created" | "failed" | "skipped";
/** Where an account's mail move is: "" not planned. */
export type MovePhase = "" | "PLANNED" | "WAITING" | "WAITING_DNS" | "CATCHING_UP" | "MOVED" | "ROLLED_BACK" | "STOPPED";

export interface MailMove {
  plannedAt: string | null;
  phase: MovePhase;
  phaseNote: string;
  announcedAt: string | null;
  announceTo: string;
  lastCopyAt: string | null;
  switchedAt: string | null;
  catchUpsDone: number;
  catchUpNote: string;
  actionMailAt: string | null;
  reminderAt: string | null;
  movedMailAt: string | null;
  ticketId: number;
  ticketNumber: string;
  /** Reminders of the records sent (by the schedule or an operator); reminderAt is the last. */
  reminders: number;
  /** What an operator should look at now, one line per cause; "" when all is well. */
  alert: string;
}

/** Where a domain's MX sends its mail: the new servers (cp4; cp4+cpanel with the old server as a backup), both at once (shared), the old server, elsewhere. */
export type MXState = "" | "cp4" | "cp4+cpanel" | "shared" | "cpanel" | "elsewhere";

/** One mail domain's switch to CP4. */
export interface MailSwitch {
  domain: string;
  /** On Xenius nameservers: cpmigrate switches it; else the customer does. */
  xeniusDns: boolean;
  nameservers: string[];
  routingBefore: string;
  switchedAt: string | null;
  mxSeenAt: string | null;
  undoneAt: string | null;
  catchUps: number;
  note: string;
  /** cPanel set to deliver the domain's mail to its MX. */
  routedAt: string | null;
  /** An operator stopped waiting for the customer's records: its mail stays on cPanel. */
  stoppedAt: string | null;
  /** The "moved" mail with the new settings for this domain. */
  movedMailAt: string | null;
  mxState: MXState;
  mxCheckedAt: string | null;
  spfMailAt: string | null;
  /** mail.<domain> on the mail proxy (apps set up with it keep working); proxyNote is what the last try found. */
  proxyAt: string | null;
  proxyNote: string;
  /** After a revert to cPanel (undoneAt): the copies back of what arrived on the mail server since the switch. Hourly while the MX still points at the new servers, then five on the catch-up schedule from mxBackAt. */
  backCopies: number;
  backCopyAt: string | null;
  backNote: string;
  mxBackAt: string | null;
}

/** The copy of the mail to the mail server: "" never, then queued, copying, copied (counts match), differs, failed. */
export type CopyStatus = "" | "queued" | "copying" | "copied" | "differs" | "failed";

/** A hosting account with mail on its cPanel server, for the Migrate accounts tab of the Mail section. */
export interface MailAccount {
  jobId: number;
  domain: string;
  cpanelUser: string;
  jobStatus: Status;
  /** The website is in CP4 (its project made a mailgroup). Not needed for the mail. */
  hasProject: boolean;
  /** The client has a CP4 organisation: needed to create its mailboxes. */
  hasOrg: boolean;
  /** Why the account is off the website list ("" when it is on it); its mail is migrated all the same. */
  removedReason: string;
  mailDomains: string[];
  /** From the last mailbox scan. */
  mailboxes: number;
  usedBytes: number;
  mailStatus: MailStatus;
  mailError: string;
  copyStatus: CopyStatus;
  copyError: string;
  /** The move: when it is planned, where it is, and why it waits. */
  plannedAt: string | null;
  phase: MovePhase;
  phaseNote: string;
  /** When a customer on their own DNS got the records (days waiting count from it), how many reminders followed, and what an operator should look at. */
  actionMailAt: string | null;
  reminders: number;
  alert: string;
  /** Mailboxes in CP4, and mailboxes that failed. */
  created: number;
  failed: number;
  updatedAt: string | null;
}

export interface MailReport {
  at: string;
  /** The run only read; nothing was created in CP4. */
  dryRun: boolean;
  /** otherOrg: the domain belongs to another CP4 organisation and was left out; an operator can choose it for the account. */
  domains: { domain: string; mailgroupId: number; linked: boolean; note?: string; otherOrg?: number; otherOrgName?: string }[];
  /** Messages in the cPanel account's own mailbox, where mail to unknown addresses goes by default. */
  mainMailMessages: number;
  autoresponders: { address: string; subject: string; active: boolean; note?: string }[];
  /** What the mail migration does not take along. */
  needsPerson: string[];
  /** Mail records CP4 changed when a domain was linked, and that were put back. */
  dnsChanges?: string[];
}

export interface MailJob {
  jobId: number;
  status: MailStatus;
  error: string;
  report: MailReport | null;
  queuedAt: string | null;
  finishedAt: string | null;
  copyStatus: CopyStatus;
  copyError: string;
  copyQueuedAt: string | null;
  copyFinishedAt: string | null;
  updatedAt: string | null;
  /** The CP4 organisation an operator chose for the account's mail (0: the hosting client's). */
  mailOrg: number;
}

export interface MailboxRow {
  address: string;
  domain: string;
  quotaBytes: number;
  unlimited: boolean;
  usedBytes: number;
  suspended: boolean;
  /** Kind of password hash on cPanel: sha512, md5, sha256, locked, empty, other, missing. Never the hash. */
  hashKind: string;
  autoresponder: boolean;
  /** False: created in CP4 but no longer on cPanel. */
  onCpanel: boolean;
  cp4MailgroupId: number;
  cp4MailboxId: number;
  /** The CP4 login (mbXXXXX). */
  cp4Username: string;
  cp4QuotaMb: number;
  cp4Status: string;
  status: MailItemStatus;
  note: string;
  /** The mail server it was copied to, how the copy went, and the counts on both sides after it. */
  mailServer: string;
  copyStatus: CopyStatus;
  copyNote: string;
  srcMessages: number;
  dstMessages: number;
  srcBytes: number;
  dstBytes: number;
  copiedAt: string | null;
  /** The message with its contacts, calendars and signatures from cPanel, put in the mailbox after the switch: when (null until done), and what it held or why it failed. */
  handoverAt: string | null;
  handoverNote: string;
}

export interface ForwarderRow {
  address: string;
  destinations: string[];
  keepCopy: boolean;
  onCpanel: boolean;
  cp4MailgroupId: number;
  status: MailItemStatus;
  note: string;
}

export interface MailAccountDetail {
  job: {
    id: number;
    domain: string;
    cpanelUser: string;
    sourceServer: string;
    status: Status;
    cp4ProjectId: number | null;
    cp4OrganisationId: number | null;
    /** Why the account is off the website list ("" when it is on it). */
    removedReason: string;
  };
  mail: MailJob;
  mailboxes: MailboxRow[];
  forwarders: ForwarderRow[];
  events: JobEvent[];
  move: MailMove;
  switches: MailSwitch[];
}

/** A rendered customer mail, not sent. */
export interface MailPreview {
  to: string;
  subject: string;
  html: string;
  text: string;
  /** Test mode: every mail goes here instead. */
  redirectTo: string;
}

/** How a server's hash file was last written. Counts only: the hashes never leave the server. */
export interface HashFileInfo {
  server: string;
  path: string;
  at: string | null;
  /** When it was last compared with cPanel; it is only rewritten (at) when a password or mailbox changed. */
  checkedAt?: string | null;
  count: number;
  /** Mailboxes in CP4 without a usable hash on cPanel (locked, empty). */
  leftOut: number;
  error: string;
  /** When an operator confirmed it is loaded on the mail server. */
  loadedAt: string | null;
}

/** Whether a cPanel server can log in on a CP4 mail server with the mail key (the copy needs it). */
export interface MailSSHCheck {
  server: string;
  mailHost: string;
  ok: boolean;
  /** "", nokey, denied, unreachable, hostkey, norsync, nobase, other. */
  problem: string;
  /** What was found, and what to do. */
  message: string;
  /** Zero time ("0001-…"): never tested. */
  checkedAt: string;
  /** Mailboxes of the server's accounts on that mail server. */
  mailboxes: number;
}

export interface MailSSHState {
  /** The mail key's path on the cPanel servers, and the login on the mail servers. */
  key: string;
  login: string;
  port: number;
  checks: MailSSHCheck[];
}
