import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import { useMailScan, useMailServers } from "./mail";

/**
 * The header of the Mail page: how many mailboxes and accounts have moved
 * to CP4, and what the last scans found on all cPanel servers together.
 */
export function MailKpiBar() {
  const { servers, scanning, isError } = useMailServers();
  const scan = useMailScan();
  const sum = (f: (s: (typeof servers)[number]) => number) => servers.reduce((n, s) => n + f(s), 0);
  const scanned = servers.filter((s) => s.scannedAt);
  const none = scanned.length === 0;
  const failedScans = servers.filter((s) => s.error).length;
  const noAnswer = sum((s) => s.failed);
  const oldest = scanned.map((s) => s.scannedAt!).sort()[0];
  const num = (n: number) => (none ? "—" : n.toLocaleString("nl-BE"));
  const unlimited = sum((s) => s.unlimited);
  const accounts = sum((s) => s.accounts);
  const mailboxes = sum((s) => s.mailboxes);
  const movedAccounts = sum((s) => s.movedAccounts);
  const movedMailboxes = sum((s) => s.movedMailboxes);
  const catchingUp = sum((s) => s.catchingUp);
  const pct = mailboxes > 0 ? Math.min(100, (movedMailboxes / mailboxes) * 100) : 0;
  const stats: { value: string; label: string; hint?: string }[] = [
    {
      value: `${movedAccounts.toLocaleString("nl-BE")} / ${num(accounts)}`,
      label: "Accounts moved to CP4",
      hint: "Accounts whose mail domains switched to CP4: their mail is delivered there",
    },
    {
      value: catchingUp.toLocaleString("nl-BE"),
      label: "Of those still catching up",
      hint: "Switched; the catch-up copies of mail that still reached cPanel are running",
    },
    { value: num(sum((s) => s.domains)), label: "Mail domains" },
    { value: none ? "—" : fmtBytes(sum((s) => s.quotaBytes)), label: "Total quota", hint: "The quotas of all mailboxes that have one, added up" },
    { value: num(unlimited), label: "Mailboxes without quota", hint: "They are not in the total quota" },
    { value: none ? "—" : fmtBytes(sum((s) => s.usedBytes)), label: "In use" },
    { value: num(sum((s) => s.suspended)), label: "Suspended mailboxes" },
    {
      value: num(sum((s) => s.elsewhereDomains)),
      label: "Domains left out, MX elsewhere",
      hint: `${sum((s) => s.elsewhereMailboxes).toLocaleString("nl-BE")} mailboxes of domains whose MX does not point at the server. They are in none of the other numbers.`,
    },
  ];

  return (
    <section className="hero">
      <div className="hero-top">
        <h1>Mail on the cPanel servers</h1>
        <div className="badges">
          {isError && <span className="badge badge-err">API unreachable</span>}
          {noAnswer > 0 && (
            <span className="badge badge-warn" title="The server answered nothing for these accounts: their mailboxes are missing from the numbers.">
              {noAnswer} accounts without an answer
            </span>
          )}
          {failedScans > 0 && (
            <span className="badge badge-err" title="Their numbers are from the scan before.">
              {failedScans} of {servers.length} servers could not be scanned
            </span>
          )}
          {scanning.length > 0 ? (
            <span className="badge">Scanning {scanning.join(", ")}…</span>
          ) : oldest ? (
            <span className="badge" title={`Oldest scan: ${fmtDate(oldest)}`}>
              {scanned.length} of {servers.length} servers scanned, {fmtShortDate(oldest)}
            </span>
          ) : (
            <span className="badge">Not scanned yet</span>
          )}
          <button type="button" className="hero-btn" onClick={() => scan.mutate(undefined)} disabled={scan.isPending || scanning.length > 0}>
            {scanning.length > 0 ? "Scanning…" : "Scan all servers"}
          </button>
        </div>
      </div>

      <div className="hero-figure">
        <span className="hero-num">{movedMailboxes.toLocaleString("nl-BE")}</span>
        <span className="hero-of">of {num(mailboxes)} mailboxes moved to CP4</span>
        {!none && <span className="hero-pct">{pct.toFixed(1)}%</span>}
      </div>
      <div className="flow" aria-hidden="true">
        {movedMailboxes > 0 && <span className="flow-seg seg-live" style={{ flex: movedMailboxes }} />}
        <span className="flow-seg seg-todo" style={{ flex: Math.max(mailboxes - movedMailboxes, 1) }} />
      </div>
      <ul className="legend legend-plain">
        {stats.map((t) => (
          <li key={t.label} className="legend-item" title={t.hint}>
            <span className="legend-num">{t.value}</span>
            <span className="legend-label">{t.label}</span>
          </li>
        ))}
      </ul>
      <p className="hero-note">Mailboxes of the accounts in the job list, for domains whose MX points at their cPanel server. Moved: the mailboxes in CP4 of accounts whose mail domains switched. A scan only reads on the servers.</p>
    </section>
  );
}
