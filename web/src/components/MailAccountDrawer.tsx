import { Fragment, useState, type ReactNode } from "react";
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import Drawer from "@mui/material/Drawer";
import IconButton from "@mui/material/IconButton";
import Stack from "@mui/material/Stack";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import { fmtBytes, fmtDate } from "../format";
import { StatusBadge } from "./StatusBadge";
import {
  COPY_BUSY,
  COPY_STATUS,
  HASH_KIND,
  ITEM_STATUS,
  MAIL_BUSY,
  MAIL_STATUS,
  PHASE,
  useMailAccount,
  useMailCopy,
  useMailOrg,
  useMailProvision,
  useMailRemind,
  useMailSwitchNow,
  useMailUndoSwitch,
} from "./mailMigration";
import { MailPreviewDialog, type MoveMail } from "./MailPreviewDialog";
import Dialog from "@mui/material/Dialog";
import DialogActions from "@mui/material/DialogActions";
import DialogContent from "@mui/material/DialogContent";
import DialogTitle from "@mui/material/DialogTitle";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import type { MailboxRow } from "../types";

const mono = { fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: 12.5 } as const;
const num = { fontVariantNumeric: "tabular-nums", whiteSpace: "nowrap" } as const;

function Section({ title, count, children }: { title: string; count?: number; children: ReactNode }) {
  return (
    <Box component="section" sx={{ mt: 3 }}>
      <Typography variant="subtitle1" component="h3" sx={{ fontFamily: "var(--display)", fontWeight: 500, mb: 1 }}>
        {title}
        {count !== undefined && (
          <Typography component="span" color="text.secondary" sx={{ ml: 1, fontSize: 14 }}>
            {count}
          </Typography>
        )}
      </Typography>
      {children}
    </Box>
  );
}

/** An address that breaks after its "@" on a narrow screen, not in the middle of a word. */
function Address({ value }: { value: string }) {
  const at = value.lastIndexOf("@");
  if (at < 0) return <>{value}</>;
  return (
    <>
      {value.slice(0, at)}
      <wbr />@{value.slice(at + 1)}
    </>
  );
}

/** How a mailbox's copy went, in one line. */
function CopyLine({ m }: { m: MailboxRow }) {
  if (!m.copyStatus) return null;
  const cs = COPY_STATUS[m.copyStatus];
  const counted = m.srcMessages > 0 || m.dstMessages > 0;
  return (
    <Stack direction="row" useFlexGap sx={{ gap: 1, alignItems: "center", flexWrap: "wrap" }}>
      <Chip size="small" color={cs.color} variant={cs.color === "default" ? "outlined" : "filled"} label={cs.label} />
      {counted && (
        <Typography variant="body2" color="text.secondary" sx={{ fontVariantNumeric: "tabular-nums" }}>
          {m.dstMessages.toLocaleString("nl-BE")} of {m.srcMessages.toLocaleString("nl-BE")} messages ({fmtBytes(m.dstBytes)}) on {m.mailServer || "the mail server"}
        </Typography>
      )}
      {m.copiedAt && (
        <Typography variant="caption" color="text.secondary">
          {fmtDate(m.copiedAt)}
        </Typography>
      )}
    </Stack>
  );
}

function ItemChip({ status }: { status: keyof typeof ITEM_STATUS }) {
  const s = ITEM_STATUS[status];
  return <Chip size="small" color={s.color} variant={s.color === "default" ? "outlined" : "filled"} label={s.label} />;
}

/** One account's mail migration, part 1: what is in CP4 and what needs a person. */
export function MailAccountDrawer({ id, onClose, onOpenJob }: { id: number | null; onClose: () => void; onOpenJob: (id: number) => void }) {
  const q = useMailAccount(id);
  const provision = useMailProvision();
  const copy = useMailCopy();
  const switchNow = useMailSwitchNow();
  const chooseOrg = useMailOrg();
  const undo = useMailUndoSwitch();
  const remind = useMailRemind();
  const [preview, setPreview] = useState<MoveMail | null>(null);
  const [confirmUndo, setConfirmUndo] = useState(false);
  const config = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: false });
  const d = q.data;
  const st = d ? MAIL_STATUS[d.mail.status] : null;
  const rep = d?.mail.report;
  const busy = !!d && MAIL_BUSY.includes(d.mail.status);
  const canRun = !!d && !!d.job.cp4OrganisationId && !busy;
  const copyBusy = !!d && COPY_BUSY.includes(d.mail.copyStatus);
  const inCP4 = d ? d.mailboxes.filter((m) => m.status === "created").length : 0;
  const copyWhy = config.data?.dryRun ? "Dry run is on: nothing is copied" : inCP4 === 0 ? "Create the mailboxes in CP4 first" : "";
  const cs = d ? COPY_STATUS[d.mail.copyStatus] : null;

  return (
    <Drawer anchor="right" open={id !== null} onClose={onClose} slotProps={{ paper: { sx: { width: { xs: "100%", md: 760 }, p: { xs: 2, sm: 3 } } } }}>
      <Stack direction="row" sx={{ alignItems: "flex-start", justifyContent: "space-between", gap: 2 }}>
        <Box sx={{ minWidth: 0 }}>
          <Typography variant="h6" component="h2" sx={{ overflowWrap: "anywhere" }}>
            {d?.job.domain ?? "…"}
          </Typography>
          {d && (
            <Typography variant="body2" color="text.secondary">
              <Box component="span" sx={mono}>
                {d.job.cpanelUser}
              </Box>{" "}
              on {d.job.sourceServer}
            </Typography>
          )}
        </Box>
        <IconButton onClick={onClose} aria-label="Close" sx={{ fontSize: 22, lineHeight: 1 }}>
          ×
        </IconButton>
      </Stack>

      {q.isError && (
        <Alert severity="error" sx={{ mt: 2 }}>
          {(q.error as Error).message}
        </Alert>
      )}

      {d && st && (
        <>
          <Stack direction="row" useFlexGap sx={{ mt: 2, gap: 1.5, alignItems: "center", flexWrap: "wrap" }}>
            <Chip color={st.color} variant={st.color === "default" ? "outlined" : "filled"} label={st.label} />
            {cs && d.mail.copyStatus && <Chip color={cs.color} variant={cs.color === "default" ? "outlined" : "filled"} label={cs.label} />}
            {d.job.removedReason ? (
              <Typography variant="body2" color="text.secondary" title={d.job.removedReason}>
                Off the website list
              </Typography>
            ) : (
              <Box
                component="button"
                type="button"
                onClick={() => onOpenJob(d.job.id)}
                sx={{ all: "unset", cursor: "pointer", display: "inline-flex", gap: 1, alignItems: "center" }}
                title="Open the website migration"
              >
                <Typography variant="body2" color="text.secondary">
                  Website
                </Typography>
                <StatusBadge status={d.job.status} />
              </Box>
            )}
            <Box sx={{ flex: 1 }} />
            <Tooltip title={d.job.cp4OrganisationId ? "" : "The client has no CP4 organisation: import the client into CP4 first"}>
              <span>
                <Button variant="contained" disabled={!canRun || provision.isPending} onClick={() => provision.mutate([d.job.id])}>
                  {d.mail.status === "MAIL_PENDING" ? "Create mailboxes in CP4" : busy ? "Running…" : "Create again"}
                </Button>
              </span>
            </Tooltip>
            <Tooltip title={copyWhy}>
              <span>
                <Button variant="contained" disabled={!!copyWhy || copyBusy || copy.isPending} onClick={() => copy.mutate([d.job.id])}>
                  {copyBusy ? "Copying…" : d.mail.copyStatus ? "Copy again" : "Copy mail"}
                </Button>
              </span>
            </Tooltip>
          </Stack>
          {d.mail.finishedAt && (
            <Typography variant="caption" color="text.secondary" sx={{ display: "block", mt: 1 }}>
              Last run finished {fmtDate(d.mail.finishedAt)}
              {rep?.dryRun ? " (dry run: nothing was created in CP4)" : ""}
            </Typography>
          )}
          {d.mail.error && (
            <Alert severity={d.mail.status === "MAIL_QUEUED" ? "info" : "error"} sx={{ mt: 2 }}>
              {d.mail.error}
            </Alert>
          )}
          {d.mail.copyError && !copyBusy && (
            <Alert severity={d.mail.copyStatus === "differs" ? "warning" : "error"} sx={{ mt: 2 }}>
              Copy: {d.mail.copyError}
            </Alert>
          )}
          {rep?.domains
            .filter((x) => x.otherOrg && x.otherOrg !== d.mail.mailOrg)
            .slice(0, 1)
            .map((x) => (
              <Alert
                key={x.domain}
                severity="warning"
                sx={{ mt: 2 }}
                action={
                  <Button color="inherit" size="small" variant="outlined" disabled={chooseOrg.isPending} onClick={() => chooseOrg.mutate({ id: d.job.id, org: x.otherOrg! })}>
                    Use organisation {x.otherOrg}
                  </Button>
                }
              >
                {x.domain} belongs to CP4 organisation {x.otherOrg}
                {x.otherOrgName ? ` (${x.otherOrgName})` : ""}, not to this account's ({d.job.cp4OrganisationId ?? "none"}), so its mail was left out. If both are the same
                customer, use that organisation for this account's mail, then create the mailboxes again.
              </Alert>
            ))}
          {d.mail.mailOrg > 0 && (
            <Alert
              severity="info"
              sx={{ mt: 2 }}
              action={
                <Button color="inherit" size="small" disabled={chooseOrg.isPending} onClick={() => chooseOrg.mutate({ id: d.job.id, org: 0 })}>
                  Undo
                </Button>
              }
            >
              This account's mail goes to CP4 organisation {d.mail.mailOrg}, as an operator chose (the hosting client's is {d.job.cp4OrganisationId ?? "none"}).
            </Alert>
          )}
          {rep?.dnsChanges && rep.dnsChanges.length > 0 && (
            <Alert severity="warning" sx={{ mt: 2 }}>
              CP4 changed mail records when a domain was linked to the mailgroup. They were put back, so mail keeps going to cPanel:
              <Box component="ul" sx={{ m: 0, mt: 0.5, pl: 2.5 }}>
                {rep.dnsChanges.map((c) => (
                  <li key={c}>{c}</li>
                ))}
              </Box>
            </Alert>
          )}

          <Section title="Mail move">
            {(() => {
              const mv = d.move;
              const ph = PHASE[mv.phase];
              const waitingOwn = d.switches.some((s) => !s.xeniusDns && !s.switchedAt);
              const anySwitched = d.switches.some((s) => !!s.switchedAt);
              const line = (label: string, value: string | null | undefined) =>
                value ? (
                  <Typography variant="body2">
                    <Box component="span" sx={{ color: "text.secondary" }}>
                      {label}:
                    </Box>{" "}
                    {value}
                  </Typography>
                ) : null;
              return (
                <Box>
                  <Stack direction="row" useFlexGap sx={{ gap: 1, alignItems: "center", flexWrap: "wrap", mb: 1 }}>
                    {mv.phase ? <Chip color={ph.color} label={ph.label} /> : <Typography color="text.secondary">Not planned yet: tick the account and use “Plan mail move”.</Typography>}
                    {mv.plannedAt && <Typography variant="body2">for {fmtDate(mv.plannedAt)}</Typography>}
                  </Stack>
                  {mv.phaseNote && (
                    <Alert severity={mv.phase === "WAITING" ? "warning" : "info"} sx={{ mb: 1 }}>
                      {mv.phaseNote}
                    </Alert>
                  )}
                  {line("Announced", mv.announcedAt ? `${fmtDate(mv.announcedAt)} to ${mv.announceTo}` : null)}
                  {line("Records mail", mv.actionMailAt ? fmtDate(mv.actionMailAt) + (mv.ticketNumber ? ` (ticket #${mv.ticketNumber})` : "") : null)}
                  {line("Reminder", mv.reminderAt ? fmtDate(mv.reminderAt) : null)}
                  {line("Last copy before the switch", mv.lastCopyAt ? fmtDate(mv.lastCopyAt) : null)}
                  {line("Switched", mv.switchedAt ? fmtDate(mv.switchedAt) : null)}
                  {line("Catch-up", mv.catchUpNote || null)}
                  {line("New settings mailed", mv.movedMailAt ? fmtDate(mv.movedMailAt) : null)}
                  {d.switches.length > 0 && (
                    <Box sx={{ overflowX: "auto", mt: 1 }}>
                      <Table size="small" sx={{ minWidth: 0, "& td, & th": { px: { xs: 0.75, sm: 2 } } }}>
                        <TableHead>
                          <TableRow>
                            <TableCell>Domain</TableCell>
                            <TableCell>DNS</TableCell>
                            <TableCell>Switch</TableCell>
                          </TableRow>
                        </TableHead>
                        <TableBody>
                          {d.switches.map((s) => (
                            <TableRow key={s.domain}>
                              <TableCell sx={{ wordBreak: "break-word" }}>{s.domain}</TableCell>
                              <TableCell sx={{ fontSize: 13 }}>
                                {s.xeniusDns ? "Xenius: we switch it" : "Customer's own: they switch it"}
                                {!s.xeniusDns && s.nameservers.length > 0 && (
                                  <Typography variant="caption" color="text.secondary" sx={{ display: "block", wordBreak: "break-word" }}>
                                    {s.nameservers.join(", ")}
                                  </Typography>
                                )}
                              </TableCell>
                              <TableCell sx={{ fontSize: 13 }}>
                                {s.switchedAt ? `${fmtDate(s.switchedAt)}, catch-up ${s.catchUps}/5` : s.undoneAt ? `undone ${fmtDate(s.undoneAt)}` : "not yet"}
                                {s.note && (
                                  <Typography variant="caption" color="error" sx={{ display: "block" }}>
                                    {s.note}
                                  </Typography>
                                )}
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </Box>
                  )}
                  <Stack direction="row" useFlexGap sx={{ gap: 1, flexWrap: "wrap", mt: 1.5 }}>
                    <Button size="small" variant="outlined" onClick={() => setPreview("announce")}>
                      Preview announcement
                    </Button>
                    <Button size="small" variant="outlined" onClick={() => setPreview("action")}>
                      Preview records mail
                    </Button>
                    <Button size="small" variant="outlined" onClick={() => setPreview("moved")}>
                      Preview “moved” mail
                    </Button>
                    {["PLANNED", "WAITING"].includes(mv.phase) && (
                      <Button size="small" variant="contained" disabled={switchNow.isPending} onClick={() => switchNow.mutate(d.job.id)}>
                        Switch now
                      </Button>
                    )}
                    {mv.phase === "WAITING_DNS" && waitingOwn && (
                      <Button size="small" variant="contained" disabled={remind.isPending} onClick={() => remind.mutate(d.job.id)}>
                        Send reminder now
                      </Button>
                    )}
                    {anySwitched && (
                      <Button size="small" color="error" variant="outlined" disabled={undo.isPending} onClick={() => setConfirmUndo(true)}>
                        Undo mail switch
                      </Button>
                    )}
                  </Stack>
                </Box>
              );
            })()}
          </Section>

          {rep && rep.domains.length > 0 && (
            <Section title="Mail domains" count={rep.domains.length}>
              <Stack direction="row" useFlexGap sx={{ gap: 1, flexWrap: "wrap" }}>
                {rep.domains.map((x) => (
                  <Chip
                    key={x.domain}
                    variant="outlined"
                    color={x.otherOrg ? "warning" : "default"}
                    label={x.otherOrg ? `${x.domain} · left out: organisation ${x.otherOrg}` : `${x.domain} · mailgroup ${x.mailgroupId}${x.linked ? " (linked now)" : ""}`}
                  />
                ))}
              </Stack>
            </Section>
          )}

          <Section title="Mailboxes" count={d.mailboxes.length}>
            {d.mailboxes.length === 0 ? (
              <Typography variant="body2" color="text.secondary">
                {d.mail.status === "MAIL_PENDING" && !d.mail.finishedAt ? "Not read yet: they are listed after the first run." : "None on the mail domains whose MX points at cPanel."}
              </Typography>
            ) : (
              <Box sx={{ overflowX: "auto" }}>
                <Table size="small" sx={{ minWidth: 0, "& td, & th": { px: { xs: 0.75, sm: 2 } } }}>
                  <TableHead>
                    <TableRow>
                      <TableCell>Address</TableCell>
                      <TableCell>Password</TableCell>
                      <TableCell align="right">In use</TableCell>
                      <TableCell>CP4 login</TableCell>
                      <TableCell>Status</TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {d.mailboxes.map((m) => {
                      const hk = HASH_KIND[m.hashKind] ?? HASH_KIND.other;
                      const extra = !!m.note || !!m.copyStatus || !!m.copyNote;
                      const split = extra ? { "& td": { borderBottom: 0 } } : undefined;
                      return (
                        <Fragment key={m.address}>
                          <TableRow sx={split}>
                            <TableCell sx={{ wordBreak: "break-word" }}>
                              <Address value={m.address} />
                              {m.autoresponder && (
                                <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
                                  autoresponder on
                                </Typography>
                              )}
                              {!m.onCpanel && (
                                <Typography variant="caption" color="warning.main" sx={{ display: "block" }}>
                                  no longer on cPanel
                                </Typography>
                              )}
                            </TableCell>
                            <TableCell>
                              <Tooltip title={hk.title}>
                                <Typography variant="body2" component="span" color={hk.ok ? "text.primary" : "warning.main"}>
                                  {hk.label}
                                </Typography>
                              </Tooltip>
                            </TableCell>
                            <TableCell align="right" sx={num}>
                              {fmtBytes(m.usedBytes)}
                              {m.cp4QuotaMb > 0 && (
                                <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
                                  of {fmtBytes(m.cp4QuotaMb * 1048576)} in CP4
                                </Typography>
                              )}
                            </TableCell>
                            <TableCell sx={mono}>{m.cp4Username || "—"}</TableCell>
                            <TableCell>
                              <ItemChip status={m.status} />
                            </TableCell>
                          </TableRow>
                          {extra && (
                            <TableRow>
                              <TableCell colSpan={5} sx={{ pt: 0, fontSize: 13, wordBreak: "break-word" }}>
                                {m.note && (
                                  <Box sx={{ color: m.status === "failed" ? "error.main" : "text.secondary", mb: m.copyStatus ? 0.75 : 0 }}>{m.note}</Box>
                                )}
                                <CopyLine m={m} />
                                {m.copyNote && (
                                  <Box sx={{ color: m.copyStatus === "failed" ? "error.main" : "warning.main", mt: 0.5 }}>{m.copyNote}</Box>
                                )}
                              </TableCell>
                            </TableRow>
                          )}
                        </Fragment>
                      );
                    })}
                  </TableBody>
                </Table>
              </Box>
            )}
          </Section>

          {d.forwarders.length > 0 && (
            <Section title="Forwarders" count={d.forwarders.length}>
              <Box sx={{ overflowX: "auto" }}>
                <Table size="small" sx={{ minWidth: 0, "& td, & th": { px: { xs: 0.75, sm: 2 } } }}>
                  <TableHead>
                    <TableRow>
                      <TableCell>Address</TableCell>
                      <TableCell>Goes to</TableCell>
                      <TableCell>Status</TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {d.forwarders.map((f) => (
                      <Fragment key={f.address}>
                        <TableRow sx={f.note ? { "& td": { borderBottom: 0 } } : undefined}>
                          <TableCell sx={{ wordBreak: "break-word" }}>
                            <Address value={f.address} />
                          </TableCell>
                          <TableCell sx={{ wordBreak: "break-word", fontSize: 13 }}>{f.destinations.join(", ")}</TableCell>
                          <TableCell>
                            <ItemChip status={f.status} />
                          </TableCell>
                        </TableRow>
                        {f.note && (
                          <TableRow>
                            <TableCell colSpan={3} sx={{ pt: 0, color: f.status === "failed" ? "error.main" : "text.secondary", fontSize: 13, wordBreak: "break-word" }}>
                              {f.note}
                            </TableCell>
                          </TableRow>
                        )}
                      </Fragment>
                    ))}
                  </TableBody>
                </Table>
              </Box>
            </Section>
          )}

          {rep && rep.autoresponders.length > 0 && (
            <Section title="Autoresponders" count={rep.autoresponders.length}>
              <Stack sx={{ gap: 1 }}>
                {rep.autoresponders.map((a) => (
                  <Box key={a.address}>
                    <Typography variant="body2">
                      <strong>{a.address}</strong>: “{a.subject}” {a.active ? "(active: becomes out-of-office on CP4)" : "(not active: left alone)"}
                    </Typography>
                    {a.note && (
                      <Typography variant="caption" color="text.secondary">
                        {a.note}
                      </Typography>
                    )}
                  </Box>
                ))}
              </Stack>
            </Section>
          )}

          {rep && (
            <Section title="Needs a person" count={rep.needsPerson.length}>
              {rep.needsPerson.length === 0 ? (
                <Typography variant="body2" color="text.secondary">
                  Nothing: everything on the mail domains is taken along.
                </Typography>
              ) : (
                <Box component="ul" sx={{ m: 0, pl: 2.5, "& li": { mb: 0.75, fontSize: 14 } }}>
                  {rep.needsPerson.map((n) => (
                    <li key={n}>{n}</li>
                  ))}
                </Box>
              )}
            </Section>
          )}

          {d.events.length > 0 && (
            <Section title="Log">
              <Box sx={{ ...mono, fontSize: 12, bgcolor: "var(--panel-2)", borderRadius: 2, p: 1.5, maxHeight: 280, overflow: "auto" }}>
                {d.events.map((e) => (
                  <Box key={e.id} sx={{ color: e.level === "error" ? "error.main" : e.level === "warn" ? "warning.main" : "text.primary", mb: 0.25 }}>
                    <Box component="span" sx={{ color: "text.secondary" }}>
                      {fmtDate(e.createdAt)}
                    </Box>{" "}
                    {e.message}
                  </Box>
                ))}
              </Box>
            </Section>
          )}
          <MailPreviewDialog id={d.job.id} mail={preview} onClose={() => setPreview(null)} />
          <Dialog open={confirmUndo} onClose={() => setConfirmUndo(false)} maxWidth="xs" fullWidth>
            <DialogTitle>Undo the mail switch?</DialogTitle>
            <DialogContent>
              <Typography sx={{ mb: 1 }}>
                The mail records of the domains on Xenius DNS go back to what they were before the switch, and cPanel delivers their mail locally again.
              </Typography>
              <Typography color="text.secondary">
                Mail delivered to the new server since the switch stays there. Domains on the customer's own DNS only get cPanel's routing back: their MX is theirs to
                change.
              </Typography>
            </DialogContent>
            <DialogActions>
              <Button onClick={() => setConfirmUndo(false)}>Cancel</Button>
              <Button
                color="error"
                variant="contained"
                onClick={() => {
                  undo.mutate(d.job.id);
                  setConfirmUndo(false);
                }}
              >
                Undo switch
              </Button>
            </DialogActions>
          </Dialog>
        </>
      )}
    </Drawer>
  );
}
