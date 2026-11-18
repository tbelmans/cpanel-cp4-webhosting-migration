import type { Job } from "../types";
import { demoHref } from "../format";

/**
 * Opens the site in a new tab: the live one (still the cPanel server until
 * DNS moves) and, once provisioned, the copy on CP4 by its demo URL. Clicks
 * do not open the row's detail drawer.
 */
export function SiteLinks({ job, labels = false }: { job: Job; labels?: boolean }) {
  return (
    <span className="site-links" onClick={(e) => e.stopPropagation()}>
      <a href={`https://${job.domain}`} target="_blank" rel="noreferrer" title={`Open https://${job.domain} (live site)`}>
        {labels ? "Live site ↗" : "↗"}
      </a>
      {job.cp4DemoUrl && (
        <a href={demoHref(job.cp4DemoUrl)} target="_blank" rel="noreferrer" title={`Open the copy on CP4: ${job.cp4DemoUrl}`}>
          {labels ? "CP4 copy ↗" : "CP4 ↗"}
        </a>
      )}
    </span>
  );
}
