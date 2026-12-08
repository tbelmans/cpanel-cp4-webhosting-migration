import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import type { Job, JobEvent, Status } from "../types";

/** The steps a job walks; REPAIR only shows when it runs. */
const STEPS = ["PROVISION", "DATA", "VERIFY", "DNS"] as const;
const STEP_LABEL: Record<string, string> = { PROVISION: "Provision", DATA: "Copy data", VERIFY: "Verify", REPAIR: "AI repair", DNS: "DNS" };
const RUNNING: Status[] = ["PROVISIONING", "MIGRATING_DATA", "VERIFYING", "REPAIRING"];

/** The step a running job is in: next_step is set when a step starts. */
function stepOf(j: Job): string {
  if (j.nextStep && j.nextStep !== "DONE") return j.nextStep;
  return { PROVISIONING: "PROVISION", MIGRATING_DATA: "DATA", VERIFYING: "VERIFY", REPAIRING: "REPAIR" }[j.status as string] ?? "";
}

/** Minutes or hours since t, short. */
function since(t: string | undefined): string {
  if (!t) return "";
  const s = Math.max(0, (Date.now() - new Date(t).getTime()) / 1000);
  if (s < 60) return `${Math.round(s)} s`;
  if (s < 3600) return `${Math.round(s / 60)} min`;
  return `${Math.floor(s / 3600)} h ${Math.round((s % 3600) / 60)} min`;
}

/** The accounts being migrated right now, the step each is in and its latest log line, and what is queued next. */
export function CurrentlyMigrating({ onOpen }: { onOpen: (id: number) => void }) {
  const busy = useQuery({ queryKey: ["jobs", "busy"], queryFn: () => api.jobs({ status: [...RUNNING, "QUEUED"], limit: 50 }) });
  const jobs = busy.data?.jobs ?? [];
  const running = jobs.filter((j) => RUNNING.includes(j.status));
  const queued = jobs.filter((j) => j.status === "QUEUED");
  const queuedTotal = (busy.data?.total ?? jobs.length) - running.length;
  const stats = useQuery({ queryKey: ["stats"], queryFn: api.stats });
  const nextNewSite = stats.data?.nextNewSiteAt;

  return (
    <section className="now" aria-labelledby="now-title">
      <div className="now-head">
        <h2 id="now-title">Currently migrating</h2>
        <span className="muted small">
          {running.length === 0 ? "nothing running" : `${running.length} running`}
          {queuedTotal > 0 && ` · ${queuedTotal} queued`}
        </span>
      </div>
      {running.length === 0 ? (
        <p className="muted now-empty">
          No site is being migrated right now.
          {queuedTotal === 0
            ? " Select accounts and use “Run batch” to start."
            : nextNewSite
              ? ` The next queued site starts at ${new Date(nextNewSite).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}.`
              : " The queue starts on the worker's next round."}
        </p>
      ) : (
        <ul className="now-list">
          {running.map((j) => (
            <NowRow key={j.id} job={j} onOpen={onOpen} />
          ))}
        </ul>
      )}
      {nextNewSite && queuedTotal > 0 && running.length > 0 && (
        <p className="small muted now-next" title="CP4 gives every new website a preview address under xeniuscloud.be with its own Let's Encrypt certificate. Let's Encrypt allows 50 a week for that domain, refilled at one per 202 minutes, so new websites start one at a time. Jobs whose CP4 project already exists are not held back.">
          Next new website from {new Date(nextNewSite).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })} (Let's Encrypt limit for xeniuscloud.be)
        </p>
      )}
      {queued.length > 0 && (
        <p className="small now-next">
          <span className="muted">Next: </span>
          {queued.slice(0, 5).map((j, i) => (
            <span key={j.id}>
              {i > 0 && ", "}
              <button className="link" onClick={() => onOpen(j.id)}>
                {j.domain}
              </button>
            </span>
          ))}
          {queuedTotal > 5 && <span className="muted"> and {queuedTotal - 5} more</span>}
        </p>
      )}
    </section>
  );
}

function NowRow({ job, onOpen }: { job: Job; onOpen: (id: number) => void }) {
  const detail = useQuery({ queryKey: ["job", job.id, "now"], queryFn: () => api.job(job.id) });
  const events: JobEvent[] = detail.data?.events ?? [];
  const step = stepOf(job);
  const started = [...events].reverse().find((e) => e.step === step && / step started/.test(e.message));
  const last = events[events.length - 1];
  const at = STEPS.indexOf(step as (typeof STEPS)[number]);
  // REPAIR sits between VERIFY and DNS.
  const pos = step === "REPAIR" ? 2 : at;

  return (
    <li className="now-row">
      <div className="now-site">
        <button className="link strong" onClick={() => onOpen(job.id)}>
          {job.domain}
        </button>
        <div className="muted small">
          {job.sourceServer || "unknown server"} · {job.cpanelUser}
          {job.attempts > 1 && ` · attempt ${job.attempts}`}
        </div>
      </div>
      <ol className="now-steps" aria-label={`Step: ${STEP_LABEL[step] ?? step}`}>
        {STEPS.map((s, i) => {
          const state = i < pos ? "done" : i === pos ? "on" : "todo";
          return (
            <li key={s} className={`now-step now-step-${state}`} aria-current={state === "on" ? "step" : undefined}>
              {state === "on" && step === "REPAIR" ? STEP_LABEL.REPAIR : STEP_LABEL[s]}
            </li>
          );
        })}
      </ol>
      <div className="now-state small">
        {started ? (
          <>
            <span className="muted">in this step for</span> <strong>{since(started.createdAt)}</strong>
          </>
        ) : (
          <span className="muted">updated {since(job.updatedAt)} ago</span>
        )}
      </div>
      <div className={`now-log small ${last?.level === "error" ? "score-bad" : last?.level === "warn" ? "warn-text" : "muted"}`} title={last?.message}>
        {last ? last.message : "…"}
      </div>
    </li>
  );
}
