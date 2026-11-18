export function fmtDate(s: string | null | undefined): string {
  if (!s) return "—";
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return s;
  return d.toLocaleString("nl-BE", { dateStyle: "short", timeStyle: "medium" });
}

export function fmtScore(score: number | null | undefined): { text: string; cls: string } {
  if (score === null || score === undefined) return { text: "—", cls: "score-none" };
  const pct = score * 100;
  return { text: `${pct.toFixed(1)}%`, cls: pct >= 95 ? "score-good" : pct >= 80 ? "score-mid" : "score-bad" };
}

export function demoHref(url: string): string {
  if (!url) return "";
  return /^https?:\/\//.test(url) ? url : `https://${url}`;
}
