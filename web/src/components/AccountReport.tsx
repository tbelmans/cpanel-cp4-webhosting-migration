import type { Job } from "../types";

/**
 * The whole account in the detail panel: which domains go where (the
 * website itself or a virtual host), cron jobs, PHP settings and redirects
 * that came along, and what someone has to do by hand.
 */
export function AccountReportView({ job }: { job: Job }) {
  const r = job.report;
  if (!r) return null;
  const switched = new Set(r.dnsSwitched ?? []);
  const sites = r.sites ?? [];
  const crons = r.crons ?? [];
  const followUps = r.followUps ?? [];
  return (
    <>
      {followUps.length > 0 && (
        <section>
          <h3>Follow up by hand</h3>
          <ul className="followups">
            {followUps.map((f) => (
              <li key={f}>{f}</li>
            ))}
          </ul>
        </section>
      )}
      <section>
        <h3>
          Account <span className="muted small">· home {r.homeSizeMb ? `${(r.homeSizeMb / 1024).toFixed(1)} GB` : "?"} (mail left out)</span>
        </h3>
        <table className="mini">
          <thead>
            <tr>
              <th>Folder</th>
              <th>Domains</th>
              <th>In CP4</th>
            </tr>
          </thead>
          <tbody>
            {sites.map((s) => (
              <tr key={s.dir}>
                <td className="mono small">{s.dir}</td>
                <td>
                  {(s.domains ?? []).map((d) => (
                    <div key={d}>
                      {d}
                      {switched.has(d) && <span className="score-good small"> · DNS → CP4</span>}
                    </div>
                  ))}
                </td>
                <td className="small">
                  {s.main ? "website" : "virtual host"}
                  {s.componentId ? <span className="muted"> #{s.componentId}</span> : !s.note && <span className="muted"> (to create)</span>}
                  {s.note && <div className={s.removed ? "muted" : "warn-text"}>{s.note}</div>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {crons.length > 0 && (
          <>
            <h4>Cron jobs</h4>
            <ul className="plain small">
              {crons.map((c, i) => (
                <li key={i} title={c.original !== c.command && c.command ? `On cPanel: ${c.original}` : undefined}>
                  <span className={c.status === "created" ? "score-good" : c.status === "failed" ? "score-bad" : "muted"}>{c.status}</span>{" "}
                  <code className="mono">
                    {c.schedule} {c.command || c.original}
                  </code>
                  {c.note && <span className="muted"> · {c.note}</span>}
                </li>
              ))}
            </ul>
          </>
        )}
        {((r.phpSettings ?? []).length > 0 || r.memoryLimit) && (
          <>
            <h4>PHP settings</h4>
            <ul className="plain small mono">
              {r.memoryLimit && <li>memory limit in CP4: {r.memoryLimit}</li>}
              {(r.phpSettings ?? []).map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
          </>
        )}
        {(r.redirects ?? []).length > 0 && (
          <>
            <h4>Redirects (kept in .htaccess)</h4>
            <ul className="plain small mono">
              {(r.redirects ?? []).map((x) => (
                <li key={x}>{x}</li>
              ))}
            </ul>
          </>
        )}
      </section>
    </>
  );
}
