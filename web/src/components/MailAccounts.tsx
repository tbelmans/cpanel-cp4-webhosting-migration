import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Checkbox from "@mui/material/Checkbox";
import Chip from "@mui/material/Chip";
import Dialog from "@mui/material/Dialog";
import DialogActions from "@mui/material/DialogActions";
import DialogContent from "@mui/material/DialogContent";
import DialogContentText from "@mui/material/DialogContentText";
import DialogTitle from "@mui/material/DialogTitle";
import FormControlLabel from "@mui/material/FormControlLabel";
import Paper from "@mui/material/Paper";
import Stack from "@mui/material/Stack";
import Switch from "@mui/material/Switch";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import TableSortLabel from "@mui/material/TableSortLabel";
import TextField from "@mui/material/TextField";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import type { MailAccount } from "../types";
import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import {
  COPY_BUSY,
  COPY_STATUS,
  MAIL_BUSY,
  useHashFiles,
  useHashFileWrite,
  useMailAccounts,
  useMailCopy,
  useMailProvision,
  useMailSSH,
  useMailSSHCheck,
  OVERDUE_DAYS,
  daysWaiting,
  mailStage,
  useHashLoaded,
  useMailPlan,
} from "./mailMigration";
import { MailPreview } from "./MailPreviewDialog";
import { MailAccountDrawer } from "./MailAccountDrawer";

const num = { fontVariantNumeric: "tabular-nums" } as const;
const mono = { fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: 12.5 } as const;

/** Why an account cannot be ticked, or null when it can. */
function blocked(a: MailAccount): string | null {
  if (!a.hasOrg) return "The client has no CP4 organisation: import the client into CP4 first";
  if (MAIL_BUSY.includes(a.mailStatus) && (a.created === 0 || COPY_BUSY.includes(a.copyStatus))) return "Queued or running";
  return null;
}

/** Next week's Tuesday at 09:00, as a datetime-local value: a sensible first date to plan for. */
function defaultMoveAt(): string {
  const d = new Date();
  d.setDate(d.getDate() + 7 + ((9 - d.getDay()) % 7));
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T09:00`;
}

/** The lines under an account's mail status: what each part of the migration did, where the status alone does not say it. */
function stageDetails(a: MailAccount): { text: string; tone?: "error" | "warning" }[] {
  const out: { text: string; tone?: "error" | "warning" }[] = [];
  if (a.created > 0 || a.failed > 0) {
    out.push({ text: `${a.created} mailbox${a.created === 1 ? "" : "es"} in CP4${a.failed ? `, ${a.failed} failed` : ""}`, tone: a.failed ? "error" : undefined });
  }
  if (a.copyStatus && a.phase) {
    // The status shows the move; the copy is said here.
    const cs = COPY_STATUS[a.copyStatus];
    out.push({ text: cs.label, tone: cs.color === "error" || cs.color === "warning" ? cs.color : undefined });
  }
  if (a.phase === "WAITING_DNS") {
    const days = daysWaiting(a.phase, a.actionMailAt);
    out.push({
      text: `${a.reminders} reminder${a.reminders === 1 ? "" : "s"}${days !== null && days >= OVERDUE_DAYS ? ": call them" : ""}`,
      tone: days !== null && days >= OVERDUE_DAYS ? "error" : undefined,
    });
  }
  if (a.plannedAt && a.phase === "WAITING") out.push({ text: `Planned for ${fmtShortDate(a.plannedAt)}` });
  return out;
}

/** The account's mail is switched to CP4: catching up or moved. One that needs a look counts as not switched, so a filter never hides it. */
const isSwitched = (a: MailAccount) => (a.phase === "CATCHING_UP" || a.phase === "MOVED") && !a.alert;

/** The account's mailboxes can be created (again): part 1. */
const canCreate = (a: MailAccount) => a.hasOrg && !MAIL_BUSY.includes(a.mailStatus);
/** The account has mailboxes in CP4 to copy mail into: parts 2 and 3. */
const canCopy = (a: MailAccount) => a.created > 0 && !COPY_BUSY.includes(a.copyStatus);

/**
 * Can this cPanel server log in on the CP4 mail servers its accounts'
 * mailboxes are on? The copy runs from here with the mail key; a mail server
 * that does not accept it is shown with what to do.
 */
function MailSSHPanel({ server }: { server: string }) {
  const q = useMailSSH(server);
  const check = useMailSSHCheck();
  const checks = q.data?.checks ?? [];
  if (checks.length === 0) return null;
  const never = (at: string) => !at || at.startsWith("0001-");
  const bad = checks.filter((c) => !c.ok && !never(c.checkedAt));
  const untested = checks.filter((c) => never(c.checkedAt));
  const button = (
    <Button color="inherit" size="small" variant="outlined" onClick={() => check.mutate(server)} disabled={check.isPending} sx={{ whiteSpace: "nowrap" }}>
      {check.isPending ? "Testing…" : "Test connections"}
    </Button>
  );
  if (bad.length > 0) {
    return (
      <Alert severity="warning" action={button} sx={{ mb: 2 }}>
        <Typography variant="subtitle2" sx={{ fontWeight: 600 }}>
          {server} cannot copy mail to {bad.length === 1 ? "a CP4 mail server" : `${bad.length} CP4 mail servers`}
        </Typography>
        <Box component="ul" sx={{ m: 0, mt: 0.5, pl: 2.5, "& li": { mb: 0.5 } }}>
          {bad.map((c) => (
            <li key={c.mailHost}>
              <strong>{c.mailHost}</strong> ({c.mailboxes} mailbox{c.mailboxes === 1 ? "" : "es"}): {c.message}{" "}
              <Typography component="span" variant="caption" color="text.secondary">
                Tested {fmtShortDate(c.checkedAt)}.
              </Typography>
            </li>
          ))}
        </Box>
      </Alert>
    );
  }
  return (
    <Alert severity={untested.length ? "info" : "success"} action={button} sx={{ mb: 2 }}>
      {untested.length
        ? `Not tested yet: can ${server} log in on ${untested.map((c) => c.mailHost).join(", ")} with ${q.data?.key}?`
        : `${server} logs in on ${checks.map((c) => c.mailHost).join(", ")} with the mail key (${q.data?.key}).`}
    </Alert>
  );
}

/** The hash file of a server: where it is and what is in it, never its contents. */
function HashFilePanel({ server }: { server: string }) {
  const files = useHashFiles();
  const write = useHashFileWrite();
  const loaded = useHashLoaded();
  const f = files.data?.servers.find((s) => s.server === server);
  const confirmed = !!f?.at && !!f.loadedAt && f.loadedAt >= f.at;
  return (
    <Paper variant="outlined" sx={{ p: 1.75, mb: 2, display: "flex", flexWrap: "wrap", gap: 1.5, alignItems: "center", justifyContent: "space-between" }}>
      <Box sx={{ minWidth: 0 }}>
        <Typography variant="subtitle2" sx={{ fontWeight: 600 }}>
          Hash file for {server}
        </Typography>
        <Typography variant="body2" color="text.secondary">
          {!f?.at
            ? "Not written yet. It is written after each account whose mailboxes were created."
            : `${f.count} mailbox${f.count === 1 ? "" : "es"} in it` +
              (f.leftOut ? `, ${f.leftOut} left out (suspended or no password on cPanel)` : "") +
              `. Written ${fmtShortDate(f.at)}` +
              (f.checkedAt && f.checkedAt !== f.at ? `, unchanged at the last check ${fmtShortDate(f.checkedAt)} (it is only rewritten when a password or mailbox changes)` : "") +
              "."}
        </Typography>
        {f?.path && (
          <Typography variant="caption" color="text.secondary" sx={{ ...mono, display: "block", overflowWrap: "anywhere" }}>
            {f.path} (on the migration host, readable by cpmigrate only)
          </Typography>
        )}
        {f?.error && (
          <Typography variant="body2" color="error" sx={{ mt: 0.5 }}>
            Last write failed: {f.error}
          </Typography>
        )}
        {f?.at && (
          <Typography variant="body2" sx={{ mt: 0.5 }} color={confirmed ? "success.main" : "warning.main"}>
            {confirmed
              ? `Confirmed loaded on the mail server ${fmtShortDate(f.loadedAt!)}.`
              : "Not confirmed loaded on the mail server since it was written: mail moves of this server wait for it."}
          </Typography>
        )}
      </Box>
      <Stack direction="row" useFlexGap sx={{ gap: 1, flexWrap: "wrap" }}>
        {f?.at && !confirmed && (
          <Tooltip title="Once the file (as written at the time shown) is loaded on the mail server: the passwords then work after the switch">
            <span>
              <Button variant="contained" onClick={() => loaded.mutate(server)} disabled={loaded.isPending}>
                Hash file loaded
              </Button>
            </span>
          </Tooltip>
        )}
        <Tooltip title="Reads the password hashes on cPanel again: customers change passwords until the mail is switched">
          <span>
            <Button variant="outlined" onClick={() => write.mutate(server)} disabled={write.isPending}>
              {write.isPending ? "Writing…" : "Write again"}
            </Button>
          </span>
        </Tooltip>
      </Stack>
    </Paper>
  );
}

/**
 * The accounts of one server with mail on it, and part 1 of their mail
 * migration: tick accounts and create their mailboxes and forwarders in CP4.
 */
export function MailAccounts({ server }: { server: string }) {
  const accounts = useMailAccounts(server);
  const provision = useMailProvision();
  const copy = useMailCopy();
  const plan = useMailPlan();
  const [planAt, setPlanAt] = useState(defaultMoveAt());
  const [shortNotice, setShortNotice] = useState(false);
  const config = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: false });
  const [picked, setPicked] = useState<Set<number>>(new Set());
  const [open, setOpen] = useState<number | null>(null);
  const [confirm, setConfirm] = useState<"create" | "copy" | "plan" | null>(null);
  const [search, setSearch] = useState("");
  const [todoOnly, setTodoOnly] = useState(false);
  const [waitingOnly, setWaitingOnly] = useState(false);
  const [hideSwitched, setHideSwitched] = useState(false);
  /** Sort by mail status: problems first ("asc") or moved first ("desc"); null keeps the server's order. */
  const [byStage, setByStage] = useState<"asc" | "desc" | null>(null);

  const all = accounts.data?.accounts ?? [];
  const waiting = all.filter((a) => a.phase === "WAITING_DNS");
  const overdue = waiting.filter((a) => (daysWaiting(a.phase, a.actionMailAt) ?? 0) >= OVERDUE_DAYS);
  const alerting = all.filter((a) => a.alert);
  const switched = all.filter(isSwitched);
  const rows = useMemo(() => {
    const q = search.trim().toLowerCase();
    const out = (accounts.data?.accounts ?? []).filter(
      (a) =>
        (!todoOnly || a.mailStatus !== "MAIL_PROVISIONED") &&
        (!waitingOnly || a.phase === "WAITING_DNS" || !!a.alert) &&
        (!hideSwitched || !isSwitched(a)) &&
        (!q || a.domain.toLowerCase().includes(q) || a.cpanelUser.toLowerCase().includes(q) || a.mailDomains.some((d) => d.includes(q))),
    );
    if (byStage) {
      const dir = byStage === "asc" ? 1 : -1;
      out.sort((a, b) => dir * (mailStage(a).order - mailStage(b).order) || a.domain.localeCompare(b.domain));
    }
    return out;
  }, [accounts.data, search, todoOnly, waitingOnly, hideSwitched, byStage]);
  const tickable = rows.filter((a) => !blocked(a));
  const chosen = tickable.filter((a) => picked.has(a.jobId));
  const allTicked = tickable.length > 0 && chosen.length === tickable.length;
  const toggle = (id: number) =>
    setPicked((p) => {
      const n = new Set(p);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  const forCreate = chosen.filter(canCreate);
  const forCopy = chosen.filter(canCopy);
  const forPlan = chosen.filter((a) => a.hasOrg && !["WAITING_DNS", "CATCHING_UP", "MOVED"].includes(a.phase));
  const list = confirm === "copy" ? forCopy : confirm === "plan" ? forPlan : forCreate;
  const listBoxes = list.reduce((n, a) => n + (confirm === "copy" ? a.created : a.mailboxes), 0);
  const listBytes = list.reduce((n, a) => n + a.usedBytes, 0);
  const copyBlocked = !config.data ? "Loading…" : config.data.dryRun ? "Dry run is on: nothing is copied" : "";

  return (
    <Box>
      <MailSSHPanel server={server} />
      <HashFilePanel server={server} />

      <Stack direction="row" useFlexGap sx={{ flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: 1.5, mb: 1.5 }}>
        <Stack direction="row" useFlexGap sx={{ gap: 1.5, alignItems: "center", flexWrap: "wrap" }}>
          <TextField
            size="small"
            type="search"
            placeholder="Search account or mail domain"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            sx={{ width: { xs: "100%", sm: 300 } }}
            slotProps={{ htmlInput: { "aria-label": "Search account or mail domain" } }}
          />
          <FormControlLabel control={<Switch checked={todoOnly} onChange={(e) => setTodoOnly(e.target.checked)} />} label="Not in CP4 yet" />
          <FormControlLabel
            control={<Switch checked={waitingOnly} onChange={(e) => setWaitingOnly(e.target.checked)} />}
            label={`Waiting for customer DNS or needs a look${waiting.length + alerting.length ? ` (${new Set([...waiting, ...alerting]).size})` : ""}`}
          />
          <Tooltip title="Hides the accounts whose mail is switched to CP4 (catching up or moved); one that needs a look stays">
            <FormControlLabel
              control={<Switch checked={hideSwitched} onChange={(e) => setHideSwitched(e.target.checked)} />}
              label={`Hide switched${switched.length ? ` (${switched.length})` : ""}`}
            />
          </Tooltip>
        </Stack>
        <Stack direction="row" useFlexGap sx={{ gap: 1.5, flexWrap: "wrap" }}>
          <Button variant="contained" disabled={forCreate.length === 0 || provision.isPending} onClick={() => setConfirm("create")}>
            Create mailboxes in CP4{forCreate.length ? ` (${forCreate.length})` : ""}
          </Button>
          <Tooltip title={copyBlocked || (plan.isPending ? "A plan is being sent: each customer gets the announcement, a few seconds per account" : "Pick a date; each customer gets the announcement now")}>
            <span>
              <Button variant="outlined" disabled={!!copyBlocked || forPlan.length === 0 || plan.isPending} onClick={() => setConfirm("plan")}>
                {plan.isPending ? "Planning…" : `Plan mail move${forPlan.length ? ` (${forPlan.length})` : ""}`}
              </Button>
            </span>
          </Tooltip>
          <Tooltip title={copyBlocked || (chosen.length > 0 && forCopy.length === 0 ? "None of the ticked accounts has mailboxes in CP4 yet" : "")}>
            <span>
              <Button variant="contained" disabled={!!copyBlocked || forCopy.length === 0 || copy.isPending} onClick={() => setConfirm("copy")}>
                Copy mail{forCopy.length ? ` (${forCopy.length})` : ""}
              </Button>
            </span>
          </Tooltip>
        </Stack>
      </Stack>

      {accounts.isError && <Alert severity="error">Could not load the accounts: {(accounts.error as Error).message}</Alert>}
      {(waiting.length > 0 || alerting.length > 0) && (
        <Alert severity={overdue.length > 0 || alerting.length > 0 ? "warning" : "info"} sx={{ mb: 1.5 }}>
          {waiting.length > 0 &&
            `${waiting.length} account${waiting.length === 1 ? " waits" : "s wait"} for the customer to change their MX` +
              (overdue.length > 0 ? `; ${overdue.length} for ${OVERDUE_DAYS} days or more: call them, or stop waiting in the account's panel` : "") +
              ". "}
          {alerting.length > 0 && `${alerting.length} account${alerting.length === 1 ? " needs" : "s need"} a look (see its panel).`}
        </Alert>
      )}

      <TableContainer component={Paper} variant="outlined">
        <Table size="small" sx={{ "& td, & th": { py: 1 } }}>
          <TableHead>
            <TableRow>
              <TableCell padding="checkbox">
                <Checkbox
                  checked={allTicked}
                  indeterminate={chosen.length > 0 && !allTicked}
                  disabled={tickable.length === 0}
                  onChange={() => setPicked(allTicked ? new Set() : new Set(tickable.map((a) => a.jobId)))}
                  slotProps={{ input: { "aria-label": "Tick every account" } }}
                />
              </TableCell>
              <TableCell>Account</TableCell>
              <TableCell sortDirection={byStage ?? false}>
                <Tooltip title="Sort: problems first, then moved first, then as listed">
                  <TableSortLabel
                    active={byStage !== null}
                    direction={byStage ?? "asc"}
                    onClick={() => setByStage((s) => (s === null ? "asc" : s === "asc" ? "desc" : null))}
                  >
                    Mail status
                  </TableSortLabel>
                </Tooltip>
              </TableCell>
              <TableCell>Mail domains</TableCell>
              <TableCell align="right">Mailboxes</TableCell>
              <TableCell align="right">In use</TableCell>
              <TableCell>Details</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {rows.map((a) => {
              const why = blocked(a);
              const stage = mailStage(a);
              const details = stageDetails(a);
              return (
                <TableRow key={a.jobId} hover onClick={() => setOpen(a.jobId)} sx={{ cursor: "pointer" }} selected={picked.has(a.jobId) && !why}>
                  <TableCell padding="checkbox" onClick={(e) => e.stopPropagation()}>
                    <Tooltip title={why ?? ""}>
                      <span>
                        <Checkbox
                          checked={picked.has(a.jobId) && !why}
                          disabled={!!why}
                          onChange={() => toggle(a.jobId)}
                          slotProps={{ input: { "aria-label": `Tick ${a.domain}` } }}
                        />
                      </span>
                    </Tooltip>
                  </TableCell>
                  <TableCell>
                    <Typography variant="body2" sx={{ fontWeight: 600 }}>
                      {a.domain}
                    </Typography>
                    <Typography variant="caption" color="text.secondary" sx={mono}>
                      {a.cpanelUser}
                    </Typography>
                  </TableCell>
                  <TableCell>
                    <Tooltip title={a.mailError || a.copyError || a.phaseNote || (a.updatedAt ? `Last change ${fmtDate(a.updatedAt)}` : "")}>
                      <Chip
                        size="small"
                        color={stage.color}
                        variant={stage.color === "default" ? "outlined" : "filled"}
                        label={stage.label}
                        sx={{ whiteSpace: "nowrap" }}
                      />
                    </Tooltip>
                  </TableCell>
                  <TableCell sx={{ fontSize: 13, overflowWrap: "anywhere", maxWidth: 260 }}>{a.mailDomains.join(", ")}</TableCell>
                  <TableCell align="right" sx={num}>
                    {a.mailboxes}
                  </TableCell>
                  <TableCell align="right" sx={{ ...num, whiteSpace: "nowrap" }}>
                    {fmtBytes(a.usedBytes)}
                  </TableCell>
                  <TableCell sx={{ fontSize: 12.5, color: "text.secondary" }}>
                    {details.map((d) => (
                      <Box key={d.text} sx={{ color: d.tone ? `${d.tone}.main` : undefined, fontWeight: d.tone === "error" ? 600 : 400 }}>
                        {d.text}
                      </Box>
                    ))}
                    {a.alert && (
                      <Tooltip title={<Box sx={{ whiteSpace: "pre-line" }}>{a.alert}</Box>}>
                        <Chip size="small" color="error" variant="outlined" label="Needs a look" sx={{ mt: 0.5 }} />
                      </Tooltip>
                    )}
                  </TableCell>
                </TableRow>
              );
            })}
            {rows.length === 0 && (
              <TableRow>
                <TableCell colSpan={7} sx={{ color: "text.secondary" }}>
                  {accounts.isLoading ? "Loading…" : search || todoOnly || waitingOnly || hideSwitched ? "No account matches." : "No account on this server has mail here. Scan the server first."}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </TableContainer>

      <Dialog open={confirm !== null} onClose={() => setConfirm(null)} maxWidth="sm" fullWidth>
        <DialogTitle>
          {confirm === "copy" ? "Copy the mail to the mail servers?" : confirm === "plan" ? "Plan the mail move" : "Create mailboxes in CP4?"}
        </DialogTitle>
        <DialogContent>
          <DialogContentText component="div">
            <Typography sx={{ mb: 1.5 }}>
              {list.length} account{list.length === 1 ? "" : "s"} with {confirm === "copy" ? "" : "about "}
              {listBoxes} mailbox{listBoxes === 1 ? "" : "es"}
              {confirm === "copy" ? ` (about ${fmtBytes(listBytes)})` : ""}:{" "}
              {list
                .slice(0, 6)
                .map((a) => a.domain)
                .join(", ")}
              {list.length > 6 ? `, and ${list.length - 6} more` : ""}.
            </Typography>
            {confirm === "plan" && (
              <Box sx={{ mb: 2 }}>
                <Stack direction="row" useFlexGap sx={{ gap: 2, alignItems: "center", flexWrap: "wrap", mb: 1.5 }}>
                  <TextField
                    type="datetime-local"
                    size="small"
                    label="Move on"
                    value={planAt}
                    onChange={(e) => setPlanAt(e.target.value)}
                    slotProps={{ inputLabel: { shrink: true } }}
                  />
                  <FormControlLabel
                    control={<Checkbox checked={shortNotice} onChange={(e) => setShortNotice(e.target.checked)} />}
                    label="Short notice (fewer than 5 working days)"
                  />
                </Stack>
                <Typography variant="body2" sx={{ mb: 1 }}>
                  Each customer gets this announcement now (in their own language). On the date: a last copy, then the switch: Xenius DNS by us, own DNS by the
                  customer with the records we send that morning. After the switch, mail that still arrives on cPanel is copied across for three days.
                </Typography>
                {list[0] && <MailPreview id={list[0].jobId} mail="announce" at={planAt} />}
              </Box>
            )}
            {confirm !== "plan" && <Typography sx={{ mb: 1 }}>For each account this</Typography>}
            {confirm === "plan" ? null : confirm === "copy" ? (
              <Box component="ul" sx={{ m: 0, pl: 2.5, "& li": { mb: 0.5 } }}>
                <li>copies every mailbox that is in CP4 from {server} straight to the mail server of its mailgroup, into the mailbox's folder there (rsync: only what changed, and what is gone on cPanel is removed there);</li>
                <li>then counts the messages per folder on both sides.</li>
              </Box>
            ) : (
              <Box component="ul" sx={{ m: 0, pl: 2.5, "& li": { mb: 0.5 } }}>
                <li>
                  links its mail domains to the account's mailgroup in CP4 (the one its website project made, or a new one for an account with only mail), and puts back any mail
                  record CP4 changes on the way;
                </li>
                <li>creates its mailboxes (with a random password) and forwarders, and turns an active autoresponder into out-of-office;</li>
                <li>writes the hash file of {server} again.</li>
              </Box>
            )}
            <Typography sx={{ mt: 1.5 }} hidden={confirm === "plan"}>
              {confirm === "copy"
                ? "Mail keeps going to cPanel: no MX changes. Copy again before the switch, and once after it; each copy only sends what changed."
                : "Mail keeps going to cPanel: nothing is copied and no MX changes. In dry run it only reads."}
            </Typography>
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setConfirm(null)}>Cancel</Button>
          <Button
            variant="contained"
            onClick={() => {
              const ids = list.map((a) => a.jobId);
              if (confirm === "copy") copy.mutate(ids);
              else if (confirm === "plan") plan.mutate({ ids, at: planAt, shortNotice });
              else provision.mutate(ids);
              setPicked(new Set());
              setConfirm(null);
            }}
          >
            {confirm === "copy" ? "Copy mail" : confirm === "plan" ? "Plan and announce" : "Create mailboxes"}
          </Button>
        </DialogActions>
      </Dialog>

      <MailAccountDrawer id={open} onClose={() => setOpen(null)} />
    </Box>
  );
}
