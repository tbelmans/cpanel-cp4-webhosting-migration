import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import type { Job, VisualPage } from "../types";
import { fmtDate } from "../format";

type Side = "source" | "target" | "diff";
const SIDES: { key: Side; label: string }[] = [
  { key: "source", label: "Old server" },
  { key: "target", label: "CP4" },
  { key: "diff", label: "Differences" },
];

/**
 * The visual check of a job: per page, the screenshot of the old server,
 * of CP4 and the differences (red) — click an image to open it full size.
 */
export function Screenshots({ job }: { job: Job }) {
  const q = useQuery({
    queryKey: ["screens", job.id, job.updatedAt],
    queryFn: () => api.screens(job.id),
    refetchInterval: false,
  });
  const v = q.data;
  if (!v || v.pages.length === 0) return null;
  const stamp = encodeURIComponent(v.checkedAt ?? "");
  return (
    <section>
      <h3>
        Screenshots{" "}
        <span className="muted small">
          · {v.checkedAt ? fmtDate(v.checkedAt) : ""} · must look {Math.round((v.threshold ?? 0) * 100)}% the same
        </span>
      </h3>
      {v.pages.map((p, i) => (
        <ShotPage key={i} jobId={job.id} page={p} stamp={stamp} />
      ))}
    </section>
  );
}

function ShotPage({ jobId, page, stamp }: { jobId: number; page: VisualPage; stamp: string }) {
  const [side, setSide] = useState<Side>(page.passed ? "target" : "diff");
  const file = page[side];
  const src = file ? `/api/jobs/${jobId}/screens/${file}?v=${stamp}` : "";
  return (
    <div className="shot">
      <div className="shot-head">
        <code className="code">{page.path}</code>
        {page.skipped ? (
          <span className="muted small">skipped: {page.note}</span>
        ) : (
          <span className={page.passed ? "score-good" : "score-bad"}>
            {page.target ? `${(page.score * 100).toFixed(1)}% the same` : page.note}
          </span>
        )}
        <div className="chips shot-tabs">
          {SIDES.filter((s) => page[s.key]).map((s) => (
            <button key={s.key} className={`chip ${side === s.key ? "chip-on" : ""}`} onClick={() => setSide(s.key)}>
              {s.label}
            </button>
          ))}
        </div>
      </div>
      {src && (
        <a className="shot-img" href={src} target="_blank" rel="noreferrer" title="Open full size">
          <img src={src} alt={`${SIDES.find((s) => s.key === side)?.label} — ${page.path}`} loading="lazy" />
        </a>
      )}
    </div>
  );
}
