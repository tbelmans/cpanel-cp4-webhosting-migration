import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Config } from "../types";
import { useToast } from "./Toasts";
import { fmtBytes, fmtDate, fmtShortDate } from "../format";
import { diskQuota, useDisk, useDiskScan } from "./disk";

/** The tabs the header can send the operator to. */
type Target = "servers" | "all" | "migrated" | "errors" | "dns";

/**
 * The header of the migration pages: how far the migration is, as one bar
 * over all accounts, the switches that decide what the worker does on its
 * own, what is waiting for a person, and the batch controls.
 */
export function KpiBar({ config, onNavigate }: { config: Config | undefined; onNavigate: (tab: Target) => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const [limit, setLimit] = useState(20);
  const disk = useDisk();
  const diskScan = useDiskScan();
  const dt = disk.data?.total;
  // A server that could not be read and has no earlier numbers leaves a hole in the totals.
  const diskFailed = (disk.data?.servers ?? []).filter((x) => x.error && x.summary.accounts === 0).map((x) => x.summary.server);

  const discover = useMutation({
    mutationFn: api.discover,
    onSuccess: (r) => {
      const inactive = [
        r.removed && `${r.removed} no longer active, removed`,
        r.inactiveKept && `${r.inactiveKept} no longer active but already migrating, kept`,
        r.restored && `${r.restored} back on the list`,
        r.excluded && `${r.excluded} with an excluded package, removed`,
      ].filter(Boolean);
      toast("ok", `Discovery: ${r.found} active accounts, ${r.inserted} new, ${r.updated} updated${inactive.length ? "; " + inactive.join(", ") : ""}`);
      qc.invalidateQueries();
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const run = useMutation({
    mutationFn: (n: number) => api.runBatch({ limit: n }),
    onSuccess: (r) => {
      toast("ok", `${r.queued} job(s) queued`);
      qc.invalidateQueries();
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const autoDns = useMutation({
    mutationFn: (on: boolean) => api.setAutoDns(on),
    onSuccess: (r) => {
      toast("ok", `Auto DNS turned ${r.autoDns ? "on" : "off"}`);
      qc.invalidateQueries({ queryKey: ["config"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const autoMail = useMutation({
    mutationFn: (on: boolean) => api.setAutoMigratedMail(on),
    onSuccess: (r) => {
      toast("ok", r.autoMigratedMail ? "Auto mail turned on: customers are mailed when their migration completes" : "Auto mail turned off");
      qc.invalidateQueries({ queryKey: ["config"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const autoRepair = useMutation({
    mutationFn: (on: boolean) => api.setAutoRepair(on),
    onSuccess: (r) => {
      toast("ok", r.autoRepair ? "Auto repair turned on: the AI looks at every copy that fails verification" : "Auto repair turned off");
      qc.invalidateQueries({ queryKey: ["config"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const flipAutoRepair = () => {
    if (!config) return;
    const on = !config.autoRepair;
    if (
      on &&
      !confirm(
        "Turn the automatic AI repair ON?\n\n" +
          "After every failed verification the AI then reads the failing copy on CP4 (code, config and logs, with passwords masked) and repairs what the move broke. " +
          "Verification runs again; when it passes, the job goes on to the DNS switch and the customer mail by itself, without anyone looking at the change first.\n\n" +
          "Every changed file keeps its original as <file>.pre-ai, and the job panel lists the changes with an Undo button.",
      )
    )
      return;
    autoRepair.mutate(on);
  };
  const flipAutoMail = () => {
    if (!config) return;
    const on = !config.autoMigratedMail;
    if (
      on &&
      !confirm(
        "Turn the automatic “migration finished” mail ON?\n\n" +
          "Every account whose migration completes with its DNS on CP4 then gets that mail by itself, once" +
          (config.mailRedirectTo ? `\n\nTest mode is on: the mails go to ${config.mailRedirectTo}, not to customers.` : ", sent to the customer.") +
          "\n\nAccounts that are already migrated are not mailed: use the button in the Migrated tab for those.",
      )
    )
      return;
    autoMail.mutate(on);
  };
  const dryRun = useMutation({
    mutationFn: (on: boolean) => api.setDryRun(on),
    onSuccess: (r) => {
      toast("ok", r.dryRun ? "Dry run turned on: jobs only run the read-only audit" : "Dry run turned off: jobs now migrate for real");
      qc.invalidateQueries({ queryKey: ["config"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });
  const flipDryRun = () => {
    if (!config) return;
    const on = !config.dryRun;
    if (!on) {
      if (!config.targetSshReady) {
        toast("error", "Set up migration.target_ssh (sshkey_id and private_key) in config.json first: a live run would fail at the DATA step.");
        return;
      }
      if (
        !confirm(
          "Turn dry run OFF?\n\n" +
            `Queued accounts will then really be migrated on ${config.cp4ApiUrl}:\n` +
            "• a CP4 project is built for each one (and billed as the package says)\n" +
            "• files and databases are copied to it\n" +
            "• DNS is switched only if Auto DNS is on and the account has Update DNS on.\n\n" +
            "Nothing changes on the cPanel servers.",
        )
      )
        return;
    }
    dryRun.mutate(on);
  };
  const flipAutoDns = () => {
    if (!config) return;
    const on = !config.autoDns;
    if (
      on &&
      !confirm(
        "Turn Auto DNS on?\n\n" +
          "From now on, every account that passes verification and uses Xenius nameservers gets its @ and www A/AAAA records " +
          "pointed at the CP4 server automatically (unless Update DNS is off for that account).\n\n" +
          "Accounts already waiting in “Verified” are not switched until you click “Run DNS step” on them." +
          (config.dryRun ? "\n\n(Dry run is on: nothing changes until dry run is turned off.)" : ""),
      )
    )
      return;
    autoDns.mutate(on);
  };
  const toggle = useMutation({
    mutationFn: (paused: boolean) => (paused ? api.resume() : api.pause()),
    onSuccess: (r) => {
      toast("ok", r.paused ? "Queue paused" : "Queue resumed");
      qc.invalidateQueries({ queryKey: ["stats"] });
    },
    onError: (e: Error) => toast("error", e.message),
  });

  const s = stats.data;
  const done = s ? s.migrated + s.completedNoDns : 0;
  // All accounts, from done to still to do. The counts add up to the total.
  const segments: { key: string; label: string; n: number; tab: Target; hint: string }[] = s
    ? [
        { key: "live", label: "Live on CP4", n: s.migrated, tab: "migrated", hint: "Migrated, and DNS points at CP4" },
        { key: "nodns", label: "Migrated, DNS untouched", n: s.completedNoDns, tab: "migrated", hint: "Migrated; DNS was left alone on purpose (hosted elsewhere, no domain, or Update DNS off)" },
        { key: "dns", label: "Waiting for DNS", n: s.dnsManual + s.verified, tab: "dns", hint: "Copied and verified; DNS still has to be changed" },
        { key: "busy", label: "In progress", n: s.queued + s.inProgress, tab: "all", hint: "Queued or being migrated right now" },
        {
          key: "attn",
          label: "Errors and blocked",
          n: s.failed + s.verificationFailed + s.missingOrg + s.closedFailed,
          tab: "errors",
          hint: `${s.failed + s.verificationFailed} failed a step or the check, ${s.missingOrg} have no CP4 organisation, ${s.closedFailed} closed as failed`,
        },
        { key: "todo", label: "Still to migrate", n: s.pending, tab: "servers", hint: "Not started yet" },
      ]
    : [];
  // What is waiting for a person, most urgent first.
  const attention: { n: number; label: string; tone: "bad" | "warn"; tab: Target; hint: string }[] = s
    ? [
        { n: s.failed + s.verificationFailed, label: "errors and failed checks", tone: "bad" as const, tab: "errors" as const, hint: "Open the Errors tab" },
        { n: s.dnsManual, label: "waiting for the customer's DNS", tone: "warn" as const, tab: "dns" as const, hint: "The customer has to change DNS: open the DNS tab" },
        { n: s.verified, label: "ready for the DNS switch", tone: "warn" as const, tab: "dns" as const, hint: "Verified and waiting for an operator to run the DNS step" },
        { n: s.missingOrg, label: "without a CP4 organisation", tone: "bad" as const, tab: "all" as const, hint: "Import the organisation in CP4, then run discovery again" },
      ].filter((a) => a.n > 0)
    : [];

  return (
    <>
    <section className="hero">
      <div className="hero-top">
        <h1>cPanel → CP4 migration</h1>
        <div className="badges">
          {config && (
            <button
              type="button"
              role="switch"
              aria-checked={config.dryRun}
              className={`switch ${config.dryRun ? "switch-dry" : "switch-live"}`}
              onClick={flipDryRun}
              disabled={dryRun.isPending}
              title={
                config.dryRun
                  ? "Dry run: jobs only run the read-only audit. Click to migrate for real."
                  : `LIVE: jobs build projects and copy data on ${config.cp4ApiUrl}. Click to go back to dry run.`
              }
            >
              <span className="switch-track">
                <span className="switch-knob" />
              </span>
              {config.dryRun ? "Dry run: on" : "LIVE"}
            </button>
          )}
          {config && (
            <button
              type="button"
              role="switch"
              aria-checked={config.autoDns}
              className={`switch ${config.autoDns ? "switch-on" : ""}`}
              onClick={flipAutoDns}
              disabled={autoDns.isPending}
              title={
                config.autoDns
                  ? "Verified accounts on Xenius nameservers get their DNS switched automatically. Click to turn off."
                  : "Verified accounts wait for “Run DNS step”. Click to turn on."
              }
            >
              <span className="switch-track">
                <span className="switch-knob" />
              </span>
              Auto DNS: {config.autoDns ? "on" : "off"}
            </button>
          )}
          {config && (
            <button
              type="button"
              role="switch"
              aria-checked={config.autoMigratedMail}
              className={`switch ${config.autoMigratedMail ? "switch-on" : ""}`}
              onClick={flipAutoMail}
              disabled={autoMail.isPending}
              title={
                config.autoMigratedMail
                  ? "Customers are mailed by themselves when their migration completes with DNS on CP4. Click to turn off."
                  : "The “migration finished” mail is only sent from the Migrated tab or the job panel. Click to send it automatically."
              }
            >
              <span className="switch-track">
                <span className="switch-knob" />
              </span>
              Auto mail: {config.autoMigratedMail ? "on" : "off"}
            </button>
          )}
          {config && (
            <button
              type="button"
              role="switch"
              aria-checked={config.autoRepair}
              className={`switch ${config.autoRepair ? "switch-on" : ""}`}
              onClick={flipAutoRepair}
              disabled={autoRepair.isPending || (!config.aiReady && !config.autoRepair)}
              title={
                !config.aiReady
                  ? "The AI repair is not configured: set migration.ai.api_key in the config file."
                  : config.autoRepair
                    ? `After a failed verification the AI (${config.aiModel}) repairs the copy on CP4 and verification runs again. Click to turn off.`
                    : "A failed verification waits for an operator. Click to let the AI repair the copy first."
              }
            >
              <span className="switch-track">
                <span className="switch-knob" />
              </span>
              Auto repair: {config.autoRepair ? "on" : "off"}
            </button>
          )}
          {s && (
            <span className={`badge ${s.paused ? "badge-warn" : ""}`}>
              Queue {s.paused ? "paused" : "running"} · {s.running} active{config ? ` / ${config.concurrency}` : ""}
            </span>
          )}
          {stats.isError && <span className="badge badge-err">API unreachable</span>}
        </div>
      </div>

      <div className="hero-figure">
        <span className="hero-num">{s ? done.toLocaleString("nl-BE") : "—"}</span>
        <span className="hero-of">of {s ? s.total.toLocaleString("nl-BE") : "…"} accounts migrated</span>
        {s && s.total > 0 && <span className="hero-pct">{((done / s.total) * 100).toFixed(done / s.total < 0.1 ? 1 : 0)}%</span>}
      </div>
      <div className="flow" role="img" aria-label={segments.map((g) => `${g.n} ${g.label.toLowerCase()}`).join(", ")}>
        {segments
          .filter((g) => g.n > 0)
          .map((g) => (
            <span key={g.key} className={`flow-seg seg-${g.key}`} style={{ flex: `${g.n} 1 0` }} title={`${g.n} ${g.label.toLowerCase()}`} />
          ))}
      </div>
      <ul className="legend">
        {segments.map((g) => (
          <li key={g.key}>
            <button type="button" className={`legend-item seg-${g.key}`} onClick={() => onNavigate(g.tab)} title={g.hint}>
              <span className="legend-dot" />
              <span className="legend-num">{g.n.toLocaleString("nl-BE")}</span>
              <span className="legend-label">{g.label}</span>
            </button>
          </li>
        ))}
      </ul>
      <div className="hero-disk">
        <div className="hero-disk-head">
          <span>Disk space of these accounts on cPanel (website, databases and mail)</span>
          <span>
            {disk.scanning ? "reading the servers…" : disk.data?.scannedAt ? <span title={fmtDate(disk.data.scannedAt)}>as of {fmtShortDate(disk.data.scannedAt)}</span> : "not read yet"}
            <button type="button" className="hero-link" onClick={() => diskScan.mutate()} disabled={diskScan.isPending || disk.scanning}>
              Refresh
            </button>
          </span>
        </div>
        {diskFailed.length > 0 && (
          <div className="hero-warn">
            {diskFailed.join(", ")} could not be read: the numbers below {diskFailed.length === disk.data?.servers.length ? "are missing" : "are incomplete"}.
          </div>
        )}
        <ul className="legend legend-plain">
          <li className="legend-item" title={dt?.unlimited ? `${dt.unlimited} accounts have no quota and are not in this sum` : "The quotas of all accounts, added up"}>
            <span className="legend-num">{dt && dt.accounts ? diskQuota(dt.quotaBytes, dt.unlimited, dt.accounts) : "—"}</span>
            <span className="legend-label">Total quota{dt?.unlimited ? ` (+ ${dt.unlimited} without quota)` : ""}</span>
          </li>
          <li className="legend-item" title="What the accounts use on the cPanel servers right now">
            <span className="legend-num">{dt && dt.accounts ? fmtBytes(dt.usedBytes) : "—"}</span>
            <span className="legend-label">In use</span>
          </li>
          <li className="legend-item" title={`The quota of the ${dt?.remainingAccounts ?? 0} accounts that are not migrated yet`}>
            <span className="legend-num">{dt && dt.accounts ? diskQuota(dt.remainingQuotaBytes, dt.remainingUnlimited, dt.remainingAccounts) : "—"}</span>
            <span className="legend-label">Quota still to migrate{dt?.remainingUnlimited ? ` (+ ${dt.remainingUnlimited} without quota)` : ""}</span>
          </li>
          <li className="legend-item" title="What the accounts that are not migrated yet use: the data that still has to be copied">
            <span className="legend-num">{dt && dt.accounts ? fmtBytes(dt.remainingUsedBytes) : "—"}</span>
            <span className="legend-label">In use, still to migrate</span>
          </li>
        </ul>
      </div>
    </section>

    <div className="hero-foot">
      <div className="attention">
        {attention.map((a) => (
          <button key={a.label} type="button" className={`attn attn-${a.tone}`} onClick={() => onNavigate(a.tab)} title={a.hint}>
            <b>{a.n}</b> {a.label}
          </button>
        ))}
        {s && attention.length === 0 && <span className="attn-none">Nothing is waiting for you.</span>}
      </div>
      <div className="controls">
        <button onClick={() => discover.mutate()} disabled={discover.isPending}>
          {discover.isPending ? "Discovering…" : "Discover accounts"}
        </button>
        <form
          className="inline"
          onSubmit={(e) => {
            e.preventDefault();
            if (limit > 0 && s?.selectedPending) run.mutate(limit);
          }}
        >
          <label>
            Batch size
            <input type="number" min={1} max={500} value={limit} onChange={(e) => setLimit(Number(e.target.value))} />
          </label>
          <button
            type="submit"
            className="primary"
            disabled={run.isPending || limit < 1 || !s?.selectedPending}
            title={s?.selectedPending ? "Queues selected pending accounts, oldest first" : "Select accounts in the Servers tab first"}
          >
            {run.isPending ? "Queuing…" : `Run batch (${Math.min(limit, s?.selectedPending ?? 0)} of ${s?.selectedPending ?? 0} selected)`}
          </button>
        </form>
        <button onClick={() => s && toggle.mutate(s.paused)} disabled={!s || toggle.isPending}>
          {s?.paused ? "Resume queue" : "Pause queue"}
        </button>
      </div>
    </div>
    </>
  );
}
