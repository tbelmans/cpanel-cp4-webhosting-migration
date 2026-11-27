import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Config } from "../types";
import { useToast } from "./Toasts";

export function KpiBar({ config }: { config: Config | undefined }) {
  const qc = useQueryClient();
  const toast = useToast();
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const [limit, setLimit] = useState(20);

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
  const kpis: { label: string; value: number | undefined; tone?: string }[] = [
    { label: "Active accounts", value: s?.total },
    { label: "Migrated & live", value: s?.migrated, tone: "good" },
    { label: "Migrated, DNS untouched", value: s?.completedNoDns, tone: "good" },
    { label: "In progress", value: s ? s.queued + s.inProgress : undefined, tone: "info" },
    { label: "Pending", value: s?.pending },
    { label: "Selected to migrate", value: s?.selectedPending, tone: "good" },
    { label: "Errors", value: s ? s.failed + s.verificationFailed : undefined, tone: "bad" },
    { label: "External DNS pending", value: s?.dnsManual, tone: "warn" },
    { label: "Awaiting DNS cutover", value: s?.verified, tone: "warn" },
    { label: "Missing CP4 org", value: s?.missingOrg, tone: "bad" },
  ];

  return (
    <section className="kpi-wrap">
      <div className="kpi-head">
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
            <span className={`badge ${s.paused ? "badge-off" : "badge-on"}`}>
              Queue {s.paused ? "paused" : "running"} · {s.running} active{config ? ` / ${config.concurrency}` : ""}
            </span>
          )}
          {stats.isError && <span className="badge badge-err">API unreachable</span>}
        </div>
      </div>

      <div className="kpis">
        {kpis.map((k) => (
          <div key={k.label} className={`kpi ${k.tone ? `kpi-${k.tone}` : ""}`}>
            <div className="kpi-value">{k.value ?? "—"}</div>
            <div className="kpi-label">{k.label}</div>
          </div>
        ))}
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
    </section>
  );
}
