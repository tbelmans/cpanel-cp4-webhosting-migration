import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import Accordion from "@mui/material/Accordion";
import AccordionDetails from "@mui/material/AccordionDetails";
import AccordionSummary from "@mui/material/AccordionSummary";
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Card from "@mui/material/Card";
import CardActionArea from "@mui/material/CardActionArea";
import Chip from "@mui/material/Chip";
import FormControlLabel from "@mui/material/FormControlLabel";
import Paper from "@mui/material/Paper";
import Stack from "@mui/material/Stack";
import Switch from "@mui/material/Switch";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableFooter from "@mui/material/TableFooter";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import TableSortLabel from "@mui/material/TableSortLabel";
import TextField from "@mui/material/TextField";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import { api } from "../api";
import type { MailDomain, MailServer } from "../types";
import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import { StatusBadge } from "./StatusBadge";
import { quotaText, useMailScan, useMailServers } from "./mail";
import { MailAccounts } from "./MailAccounts";
import { MailAccountDrawer } from "./MailAccountDrawer";
import { useMailAccounts } from "./mailMigration";

/** The tabs of the mail section. */
export type MailTab = "domains" | "accounts";

type SortKey = "domain" | "mailboxes" | "quota" | "used";

const num = { fontVariantNumeric: "tabular-nums" } as const;

/**
 * One line of a server card: a label and its value. Each line divides its
 * own width, so one long value (the scan's date) does not squeeze the
 * labels of the other lines, and nothing leaves the card.
 */
function Stat({ label, value, title }: { label: string; value: string | number; title?: string }) {
  const v = (
    <Typography variant="body2" sx={{ ...num, flex: "none", textAlign: "right" }}>
      {value}
    </Typography>
  );
  return (
    <Box sx={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: 1.5, minWidth: 0 }}>
      <Typography variant="body2" color="text.secondary" noWrap sx={{ minWidth: 0 }}>
        {label}
      </Typography>
      {title ? <Tooltip title={title}>{v}</Tooltip> : v}
    </Box>
  );
}

function ServerCard({ s, selected, onSelect }: { s: MailServer; selected: boolean; onSelect: () => void }) {
  return (
    <Card
      sx={(t) => ({
        borderColor: selected ? (t.vars || t).palette.primary.main : (t.vars || t).palette.divider,
        boxShadow: selected ? `0 0 0 1px ${(t.vars || t).palette.primary.main}` : "none",
        backgroundColor: selected ? "var(--accent-soft)" : undefined,
      })}
    >
      <CardActionArea onClick={onSelect} aria-pressed={selected} sx={{ p: 1.75, height: "100%", display: "block" }}>
        <Stack direction="row" sx={{ alignItems: "center", justifyContent: "space-between", gap: 1 }}>
          <Typography sx={{ fontFamily: "var(--display)", fontWeight: 500, fontSize: 16 }}>{s.server}</Typography>
          {s.scanning ? (
            <Chip size="small" color="info" variant="outlined" label="scanning…" />
          ) : s.error ? (
            <Tooltip title={s.error}>
              <Chip size="small" color="error" label="scan failed" />
            </Tooltip>
          ) : null}
        </Stack>
        <Typography sx={{ ...num, fontFamily: "var(--display)", fontSize: 30, fontWeight: 500, lineHeight: 1.2, mt: 0.5 }}>{s.scannedAt ? s.mailboxes.toLocaleString("nl-BE") : "—"}</Typography>
        <Typography variant="caption" color="text.secondary">
          mailboxes
        </Typography>
        <Box sx={{ display: "grid", rowGap: 0.25, mt: 1.25 }}>
          <Stat label="Domains with mail" value={s.domains} />
          <Stat label="Accounts with mail" value={s.accounts} />
          <Stat label="Total quota" value={s.mailboxes ? fmtBytes(s.quotaBytes) : "—"} title="The quotas of the mailboxes that have one, added up" />
          <Stat label="Without quota" value={s.unlimited} title="Mailboxes that have no quota set" />
          <Stat label="In use" value={fmtBytes(s.usedBytes)} />
          <Stat label="Last scan" value={s.scannedAt ? fmtShortDate(s.scannedAt) : "never"} title={s.scannedAt ? fmtDate(s.scannedAt) : undefined} />
        </Box>
      </CardActionArea>
    </Card>
  );
}

/**
 * Mailboxes on the cPanel servers: per server and per domain how many
 * there are and what quota they have. The numbers come from a scan of the
 * servers; nothing is changed on them. The totals of all servers are in
 * the page's header (MailKpiBar).
 */
export function MailView({ tab, server, onServer }: { tab: MailTab; server: string | null; onServer: (server: string) => void }) {
  const { servers: list, isError, isLoading, error } = useMailServers();
  const scan = useMailScan();
  const chosen = server;
  const setChosen = onServer;
  // An account opened from a domain row; another tab or server closes it.
  const [openAccount, setOpenAccount] = useState<number | null>(null);
  useEffect(() => setOpenAccount(null), [tab, server]);
  const current: MailServer | undefined = list.find((s) => s.server === chosen) ?? list.find((s) => s.mailboxes > 0) ?? list[0];

  const domains = useQuery({
    queryKey: ["mail-domains", current?.server, current?.scannedAt],
    queryFn: () => api.mailDomains(current!.server),
    enabled: !!current,
    refetchInterval: false,
  });
  const view = tab;
  const [search, setSearch] = useState("");
  const [hideMoved, setHideMoved] = useState(() => localStorage.getItem("mail-domains-hide-moved") === "1");
  const toggleHideMoved = (on: boolean) => {
    setHideMoved(on);
    localStorage.setItem("mail-domains-hide-moved", on ? "1" : "0");
  };
  // The accounts whose mail move is finished (phase MOVED), by job id.
  const accounts = useMailAccounts(current?.server);
  const moved = useMemo(() => new Set((accounts.data?.accounts ?? []).filter((a) => a.phase === "MOVED").map((a) => a.jobId)), [accounts.data]);
  const [sort, setSort] = useState<{ key: SortKey; desc: boolean }>({ key: "mailboxes", desc: true });
  const rows = useMemo(() => {
    const q = search.trim().toLowerCase();
    // Only domains whose mail is delivered to this server: MX pointing elsewhere is left out.
    const all = (domains.data?.domains ?? []).filter(
      (d) =>
        d.mxHere &&
        !(hideMoved && d.jobId && moved.has(d.jobId)) &&
        (!q || d.domain.includes(q) || d.cpanelUser.toLowerCase().includes(q) || d.jobDomain.toLowerCase().includes(q)),
    );
    const val = (d: MailDomain): number | string =>
      sort.key === "domain" ? d.domain : sort.key === "mailboxes" ? d.mailboxes : sort.key === "quota" ? d.quotaBytes : d.usedBytes;
    return [...all].sort((a, b) => {
      const x = val(a);
      const y = val(b);
      const c = typeof x === "string" ? x.localeCompare(y as string) : x - (y as number);
      return (sort.desc ? -c : c) || a.domain.localeCompare(b.domain);
    });
  }, [domains.data, search, sort, hideMoved, moved]);
  const movedHere = useMemo(() => (domains.data?.domains ?? []).filter((d) => d.mxHere && d.jobId && moved.has(d.jobId)).length, [domains.data, moved]);
  const elsewhere = useMemo(() => (domains.data?.domains ?? []).filter((d) => !d.mxHere).sort((a, b) => a.domain.localeCompare(b.domain)), [domains.data]);
  const total = rows.reduce(
    (t, d) => ({ mailboxes: t.mailboxes + d.mailboxes, unlimited: t.unlimited + d.unlimited, quota: t.quota + d.quotaBytes, used: t.used + d.usedBytes }),
    { mailboxes: 0, unlimited: 0, quota: 0, used: 0 },
  );
  const head = (key: SortKey, label: string, numeric = false) => (
    <TableCell align={numeric ? "right" : "left"} sortDirection={sort.key === key ? (sort.desc ? "desc" : "asc") : false}>
      <TableSortLabel
        active={sort.key === key}
        direction={sort.key === key && !sort.desc ? "asc" : "desc"}
        onClick={() => setSort((s) => ({ key, desc: s.key === key ? !s.desc : key !== "domain" }))}
      >
        {label}
      </TableSortLabel>
    </TableCell>
  );

  if (isError) return <Alert severity="error">Could not load the mail overview: {(error as Error).message}</Alert>;
  if (isLoading) return <Typography color="text.secondary">Loading…</Typography>;
  if (list.length === 0) return <Alert severity="info">No cPanel servers are configured (migration.cpanel_servers).</Alert>;

  return (
    <Box sx={{ pt: 2 }}>
      <Box sx={{ display: "grid", gridTemplateColumns: { xs: "repeat(2, minmax(0, 1fr))", sm: "repeat(auto-fit, minmax(190px, 1fr))" }, gap: 1.5, mb: 3 }}>
        {list.map((s) => (
          <ServerCard key={s.server} s={s} selected={current?.server === s.server} onSelect={() => setChosen(s.server)} />
        ))}
      </Box>

      {current && (
        <Box component="section">
          <Stack direction="row" useFlexGap sx={{ flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: 1.5, mb: 1.5 }}>
            <Box>
              <Typography variant="h6" component="h2">
                {current.server}
              </Typography>
              <Typography variant="body2" color="text.secondary">
                {current.scannedAt
                  ? `${current.domains} domains with mail, ${current.mailboxes} mailboxes` +
                    (current.suspended ? `, ${current.suspended} suspended` : "") +
                    `. ${current.checked} accounts checked ${fmtShortDate(current.scannedAt)}.`
                  : "Not scanned yet."}
              </Typography>
            </Box>
            <Stack direction="row" useFlexGap sx={{ gap: 1.5, alignItems: "center", flexWrap: "wrap" }}>
              {current.scannedAt && view === "domains" && (
                <FormControlLabel
                  control={<Switch checked={hideMoved} onChange={(e) => toggleHideMoved(e.target.checked)} />}
                  label={`Hide finished migrations${movedHere ? ` (${movedHere})` : ""}`}
                />
              )}
              {current.scannedAt && view === "domains" && (
                <TextField
                  size="small"
                  type="search"
                  placeholder="Search domain or cPanel account"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  sx={{ width: { xs: "100%", sm: 320 } }}
                  slotProps={{ htmlInput: { "aria-label": "Search domain or cPanel account" } }}
                />
              )}
              <Button variant="outlined" onClick={() => scan.mutate(current.server)} disabled={scan.isPending || current.scanning}>
                {current.scanning ? "Scanning…" : `Scan ${current.server}`}
              </Button>
            </Stack>
          </Stack>

          {current.error && (
            <Alert severity="error" sx={{ mb: 1.5 }}>
              The last scan of {current.server} failed ({fmtDate(current.scannedAt)}): {current.error}
              {current.mailboxes > 0 ? " The numbers below are from the scan before." : ""}
            </Alert>
          )}
          {!current.error && current.failed > 0 && (
            <Alert severity="warning" sx={{ mb: 1.5 }}>
              The server gave no answer for {current.failed} of the {current.checked} accounts. Their mailboxes are missing below.
            </Alert>
          )}
          {domains.isError && (
            <Alert severity="error" sx={{ mb: 1.5 }}>
              Could not load the domains: {(domains.error as Error).message}
            </Alert>
          )}

          {!current.scannedAt ? (
            <Alert severity="info">Use “Scan {current.server}” to read its mailboxes.</Alert>
          ) : view === "accounts" ? (
            <MailAccounts key={current.server} server={current.server} />
          ) : (
            <>
              <TableContainer component={Paper} variant="outlined">
                <Table size="small" sx={{ "& td, & th": { py: 1.1 } }}>
                  <TableHead>
                    <TableRow>
                      {head("domain", "Domain")}
                      <TableCell>cPanel account</TableCell>
                      <TableCell>Hosting account</TableCell>
                      {head("mailboxes", "Mailboxes", true)}
                      {head("quota", "Total quota", true)}
                      {head("used", "In use", true)}
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {rows.map((d) => (
                      <TableRow
                        key={d.cpanelUser + "/" + d.domain}
                        hover={!!d.jobId}
                        onClick={() => d.jobId && setOpenAccount(d.jobId)}
                        sx={{ cursor: d.jobId ? "pointer" : "default" }}
                        title={d.jobId ? "Open the account's mail migration" : undefined}
                      >
                        <TableCell sx={{ fontWeight: 600 }}>
                          <Tooltip title={d.mx ? `MX: ${d.mx}` : ""} placement="right">
                            <span>{d.domain}</span>
                          </Tooltip>
                        </TableCell>
                        <TableCell sx={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: 12.5 }}>{d.cpanelUser}</TableCell>
                        <TableCell>
                          {d.jobId ? (
                            <Stack direction="row" useFlexGap sx={{ gap: 1, alignItems: "center", flexWrap: "wrap" }}>
                              {d.jobStatus && <StatusBadge status={d.jobStatus} />}
                              {d.jobDomain !== d.domain && (
                                <Typography variant="caption" color="text.secondary">
                                  {d.jobDomain}
                                </Typography>
                              )}
                            </Stack>
                          ) : (
                            <Typography variant="body2" color="text.secondary">
                              not in the job list
                            </Typography>
                          )}
                        </TableCell>
                        <TableCell align="right" sx={num}>
                          {d.mailboxes}
                          {d.suspended > 0 && (
                            <Typography component="span" variant="caption" color="text.secondary">
                              {" "}
                              ({d.suspended} suspended)
                            </Typography>
                          )}
                        </TableCell>
                        <TableCell align="right" sx={{ ...num, whiteSpace: "nowrap" }}>
                          {quotaText(d.quotaBytes, d.unlimited, d.mailboxes)}
                        </TableCell>
                        <TableCell align="right" sx={{ ...num, whiteSpace: "nowrap" }}>
                          {fmtBytes(d.usedBytes)}
                        </TableCell>
                      </TableRow>
                    ))}
                    {rows.length === 0 && (
                      <TableRow>
                        <TableCell colSpan={6} sx={{ color: "text.secondary" }}>
                          {domains.isLoading
                            ? "Loading…"
                            : search
                              ? "No domain matches the search."
                              : hideMoved && movedHere
                                ? "Every domain's mail has moved; switch off Hide finished migrations to see them."
                                : "No account on this server has a mailbox."}
                        </TableCell>
                      </TableRow>
                    )}
                  </TableBody>
                  {rows.length > 1 && (
                    <TableFooter>
                      <TableRow sx={{ "& td": { borderBottom: 0 } }}>
                        <TableCell>{rows.length} domains</TableCell>
                        <TableCell />
                        <TableCell />
                        <TableCell align="right" sx={num}>
                          {total.mailboxes}
                        </TableCell>
                        <TableCell align="right" sx={{ ...num, whiteSpace: "nowrap" }}>
                          {quotaText(total.quota, total.unlimited, total.mailboxes)}
                        </TableCell>
                        <TableCell align="right" sx={{ ...num, whiteSpace: "nowrap" }}>
                          {fmtBytes(total.used)}
                        </TableCell>
                      </TableRow>
                    </TableFooter>
                  )}
                </Table>
              </TableContainer>

              {elsewhere.length > 0 && (
                <Accordion variant="outlined" disableGutters sx={{ mt: 2, "&::before": { display: "none" } }}>
                  <AccordionSummary expandIcon={<span aria-hidden="true">▾</span>}>
                    <Typography variant="body2" color="text.secondary">
                      {elsewhere.length} domains with {elsewhere.reduce((n, d) => n + d.mailboxes, 0)} mailboxes are left out: their MX does not point at {current.server}
                    </Typography>
                  </AccordionSummary>
                  <AccordionDetails sx={{ p: 0 }}>
                    <TableContainer>
                      <Table size="small">
                        <TableHead>
                          <TableRow>
                            <TableCell>Domain</TableCell>
                            <TableCell>cPanel account</TableCell>
                            <TableCell>Mail goes to (MX)</TableCell>
                            <TableCell align="right">Mailboxes here</TableCell>
                          </TableRow>
                        </TableHead>
                        <TableBody>
                          {elsewhere.map((d) => (
                            <TableRow key={d.cpanelUser + "/" + d.domain}>
                              <TableCell>{d.domain}</TableCell>
                              <TableCell sx={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: 12.5 }}>{d.cpanelUser}</TableCell>
                              <TableCell sx={{ fontSize: 13, overflowWrap: "anywhere" }}>{d.mx || "—"}</TableCell>
                              <TableCell align="right" sx={num}>
                                {d.mailboxes}
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </TableContainer>
                  </AccordionDetails>
                </Accordion>
              )}
            </>
          )}
        </Box>
      )}
      <MailAccountDrawer id={openAccount} onClose={() => setOpenAccount(null)} />
    </Box>
  );
}
