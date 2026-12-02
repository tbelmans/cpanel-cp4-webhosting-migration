import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import { useMailScan, useMailServers } from "./mail";

/**
 * The header of the Mail page: what the last scans found on all cPanel
 * servers together, where the other pages show how far the migration is.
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
  const stats: { value: string; label: string; hint?: string }[] = [
    { value: num(sum((s) => s.accounts)), label: "Accounts with mail" },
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
        <span className="hero-num">{num(sum((s) => s.mailboxes))}</span>
        <span className="hero-of">mailboxes on {num(sum((s) => s.domains))} domains</span>
      </div>
      <ul className="legend legend-plain">
        {stats.map((t) => (
          <li key={t.label} className="legend-item" title={t.hint}>
            <span className="legend-num">{t.value}</span>
            <span className="legend-label">{t.label}</span>
          </li>
        ))}
      </ul>
      <p className="hero-note">Mailboxes of the accounts in the job list, for domains whose MX points at their cPanel server. A scan only reads on the servers.</p>
    </section>
  );
}
