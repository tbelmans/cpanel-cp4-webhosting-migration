import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import Paper from "@mui/material/Paper";
import Stack from "@mui/material/Stack";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import { useMailScan, useMailServers } from "./mail";

type Tone = "success" | "error" | "warning" | "info" | undefined;

function Tile({ value, label, tone, hint }: { value: string | number; label: string; tone?: Tone; hint?: string }) {
  const tile = (
    <Paper
      variant="outlined"
      sx={(t) => ({ px: 1.5, py: 1.25, borderLeftWidth: 4, borderLeftColor: tone ? (t.vars || t).palette[tone].main : (t.vars || t).palette.divider, minWidth: 0 })}
    >
      <Typography sx={{ fontSize: 24, fontWeight: 650, lineHeight: 1.3, fontVariantNumeric: "tabular-nums", whiteSpace: "nowrap" }}>{value}</Typography>
      <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
        {label}
      </Typography>
    </Paper>
  );
  return hint ? <Tooltip title={hint}>{tile}</Tooltip> : tile;
}

/**
 * The header of the Mail page: what the last scans found on all cPanel
 * servers together, where the other pages show the migration's numbers.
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

  return (
    <Paper variant="outlined" sx={{ p: 2, borderRadius: 2.5, boxShadow: "var(--shadow)" }} component="section">
      <Stack direction="row" spacing={1.5} useFlexGap sx={{ flexWrap: "wrap", alignItems: "center", justifyContent: "space-between" }}>
        <Typography component="h1" sx={{ fontSize: 20, fontWeight: 650, m: 0 }}>
          Mail on the cPanel servers
        </Typography>
        <Stack direction="row" spacing={1} useFlexGap sx={{ flexWrap: "wrap", alignItems: "center" }}>
          {isError && <Chip size="small" color="error" label="API unreachable" />}
          {noAnswer > 0 && (
            <Tooltip title="The server answered nothing for these accounts: their mailboxes are missing from the numbers.">
              <Chip size="small" color="warning" variant="outlined" label={`${noAnswer} accounts without an answer`} />
            </Tooltip>
          )}
          {failedScans > 0 && (
            <Tooltip title="Their numbers are from the scan before.">
              <Chip size="small" color="error" label={`${failedScans} of ${servers.length} servers could not be scanned`} />
            </Tooltip>
          )}
          {scanning.length > 0 ? (
            <Chip size="small" color="info" variant="outlined" label={`Scanning ${scanning.join(", ")}…`} />
          ) : oldest ? (
            <Tooltip title={`Oldest scan: ${fmtDate(oldest)}`}>
              <Chip size="small" variant="outlined" label={`${scanned.length} of ${servers.length} servers scanned, ${fmtShortDate(oldest)}`} />
            </Tooltip>
          ) : (
            <Chip size="small" variant="outlined" label="Not scanned yet" />
          )}
          <Button variant="contained" onClick={() => scan.mutate(undefined)} disabled={scan.isPending || scanning.length > 0}>
            {scanning.length > 0 ? "Scanning…" : "Scan all servers"}
          </Button>
        </Stack>
      </Stack>

      <Box sx={{ display: "grid", gridTemplateColumns: { xs: "repeat(2, 1fr)", sm: "repeat(auto-fit, minmax(140px, 1fr))" }, gap: 1.25, mt: 1.75 }}>
        <Tile value={num(sum((s) => s.mailboxes))} label="Mailboxes" tone="info" />
        <Tile value={num(sum((s) => s.domains))} label="Domains with mail" />
        <Tile value={num(sum((s) => s.accounts))} label="Accounts with mail" />
        <Tile
          value={none ? "—" : fmtBytes(sum((s) => s.quotaBytes))}
          label="Total quota"
          hint="The quotas of all mailboxes that have one, added up. Mailboxes without a quota are counted next to it."
        />
        <Tile value={num(sum((s) => s.unlimited))} label="Mailboxes without quota" tone={sum((s) => s.unlimited) > 0 ? "warning" : undefined} />
        <Tile value={none ? "—" : fmtBytes(sum((s) => s.usedBytes))} label="In use" tone="success" />
        <Tile value={num(sum((s) => s.suspended))} label="Suspended mailboxes" />
        <Tile
          value={num(sum((s) => s.elsewhereDomains))}
          label="Domains left out, MX elsewhere"
          hint={`${sum((s) => s.elsewhereMailboxes).toLocaleString("nl-BE")} mailboxes of domains whose MX does not point at the server. They are in none of the other numbers.`}
        />
      </Box>

      <Typography variant="caption" color="text.secondary">
        Mailboxes of the accounts in the job list, for domains whose MX points at their cPanel server. A scan only reads on the servers.
      </Typography>
    </Paper>
  );
}
