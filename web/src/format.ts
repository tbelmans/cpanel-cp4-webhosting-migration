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

/** A size in bytes as KB, MB, GB or TB (1024-based, as cPanel counts quota). */
export function fmtBytes(n: number | null | undefined): string {
  if (!n || n <= 0) return "0";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  // Enough digits to tell two large totals apart: 2.04 TB and 1.96 TB, not twice "2.0 TB".
  const digits = i === 0 || v >= 100 ? 0 : v >= 10 || i < 4 ? 1 : 2;
  return `${v.toFixed(digits)} ${units[i]}`;
}

/** A date and time in little room: "27/11 15:17" (the year only when it is not this one). */
export function fmtShortDate(s: string | null | undefined): string {
  if (!s) return "—";
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return s;
  const sameYear = d.getFullYear() === new Date().getFullYear();
  return d.toLocaleString("nl-BE", { day: "2-digit", month: "2-digit", year: sameYear ? undefined : "numeric", hour: "2-digit", minute: "2-digit" }).replace(",", "");
}
