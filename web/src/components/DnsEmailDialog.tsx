import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Job } from "../types";
import { fmtDate } from "../format";
import { useToast } from "./Toasts";

const LANG_LABEL: Record<string, string> = { nl: "Nederlands", fr: "Français", en: "English" };

/** Can this job get the "change your DNS" mail? */
export function canMailDns(j: Job): boolean {
  return j.isXeniusNs === false && !!j.targetServerIp;
}

/** Can this job get the "your website has moved" mail? */
export function canMailMigrated(j: Job): boolean {
  return j.status === "DNS_UPDATED";
}

/**
 * Previews and sends a customer mail in the my.xenius.be layout: the one
 * that asks to point DNS at the CP4 server ("dns", the default), or the
 * one that says the migration is finished ("migrated"). The preview is
 * the mail itself, rendered by the server.
 */
export function DnsEmailDialog({ job, onClose, kind = "dns" }: { job: Job; onClose: () => void; kind?: "dns" | "migrated" }) {
  const isDns = kind === "dns";
  const what = isDns ? "DNS instructions" : "Migration finished mail";
  const qc = useQueryClient();
  const toast = useToast();
  const [to, setTo] = useState(job.clientEmail);
  const [lang, setLang] = useState("");
  const [debouncedTo, setDebouncedTo] = useState(to);
  useEffect(() => {
    const t = setTimeout(() => setDebouncedTo(to), 400);
    return () => clearTimeout(t);
  }, [to]);

  const preview = useQuery({
    queryKey: [isDns ? "dns-email" : "migrated-email", job.id, debouncedTo, lang],
    queryFn: () => (isDns ? api.dnsEmailPreview(job.id, debouncedTo, lang) : api.migratedEmailPreview(job.id, debouncedTo, lang)),
    refetchInterval: false,
  });
  useEffect(() => {
    if (!lang && preview.data) setLang(preview.data.language);
  }, [lang, preview.data]);

  const send = useMutation({
    mutationFn: () => (isDns ? api.sendDnsEmail(job.id, to.trim(), lang) : api.sendMigratedEmail(job.id, to.trim(), lang)),
    onSuccess: (r) => {
      const ticket = r.ticketCreated ? `; ticket #${r.ticket} opened` : "";
      toast("ok", (r.sentTo === to.trim() ? `${what} sent to ${r.sentTo}` : `Test mode: sent to ${r.sentTo} instead of ${to.trim()}`) + ticket);
      qc.invalidateQueries();
      onClose();
    },
    onError: (e: Error) => toast("error", e.message),
  });

  const d = preview.data;
  const submit = () => {
    if (!d) return;
    const again = d.sentAt ? `\n\nAlready sent on ${fmtDate(d.sentAt)} to ${d.sentTo}.` : "";
    const test = d.redirectTo ? `\n\nTest mode: it goes to ${d.redirectTo}, not to the customer.` : "";
    const ticket = !isDns || !d.ticketReady
      ? ""
      : d.redirectTo
        ? `\n\nA test ticket is opened in the help desk for ${d.redirectTo}.`
        : d.ticketNumber
          ? `\n\nTicket #${d.ticketNumber} exists already: no new ticket.`
          : `\n\nA ticket is opened in the help desk for ${to.trim()}.`;
    if (confirm(`Send “${d.subject}” to ${to.trim()}?${again}${test}${ticket}`)) send.mutate();
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" role="dialog" aria-label={`Send ${what.toLowerCase()}`} onClick={(e) => e.stopPropagation()}>
        <header className="modal-head">
          <h2>
            {what} for {job.domain}
          </h2>
          <button className="link close" onClick={onClose} aria-label="Close">
            ×
          </button>
        </header>

        {d && !d.mailReady && (
          <div className="inline-error">Mail is not set up: fill in migration.smtp (host, from) in config.json and restart.</div>
        )}
        {d?.redirectTo && (
          <div className="notice">
            Test mode (migration.smtp.redirect_to): this mail goes to <b>{d.redirectTo}</b>, not to the customer.
          </div>
        )}
        {isDns && d && d.mailReady && (
          <div className="notice">
            {!d.ticketReady
              ? "No help desk ticket is opened: migration.support (url, token, department_id, status_id, priority_id) is not set in config.json."
              : d.redirectTo
                ? `Sending also opens a test ticket in the help desk, for ${d.redirectTo}.`
                : d.ticketNumber
                  ? `Help desk ticket #${d.ticketNumber} was opened for this account; sending again does not open another.`
                  : "Sending also opens a help desk ticket in the customer's name, with this mail as its text."}
          </div>
        )}
        {d?.sentAt && (
          <div className="notice">
            Already sent on {fmtDate(d.sentAt)} to {d.sentTo}.
          </div>
        )}

        <div className="modal-form">
          <label>
            To
            <input type="email" value={to} onChange={(e) => setTo(e.target.value)} placeholder="customer@example.be" />
          </label>
          <label>
            Language
            <select value={lang} onChange={(e) => setLang(e.target.value)}>
              {(d?.languages ?? ["nl", "fr", "en"]).map((l) => (
                <option key={l} value={l}>
                  {LANG_LABEL[l] ?? l}
                </option>
              ))}
            </select>
          </label>
        </div>

        {preview.isError && <div className="inline-error">{(preview.error as Error).message}</div>}
        {d && (
          <>
            <div className="mail-subject">
              <span className="muted small">Subject</span> {d.subject}
            </div>
            <iframe className="mail-preview" title="Mail preview" sandbox="" srcDoc={d.html} />
          </>
        )}
        {preview.isLoading && <p className="muted">Rendering…</p>}

        <div className="modal-actions">
          <button onClick={onClose}>Cancel</button>
          <button className="primary" onClick={submit} disabled={!d || !d.mailReady || !to.trim() || send.isPending}>
            {send.isPending ? "Sending…" : d?.sentAt ? "Send again" : "Send email"}
          </button>
        </div>
      </div>
    </div>
  );
}
