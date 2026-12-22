const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

function formatDayMonth(d: Date, refYear: number): string {
  const label = `${d.getDate()} ${MONTHS[d.getMonth()] ?? "Jan"}`;
  return d.getFullYear() === refYear ? label : `${label} ${d.getFullYear()}`;
}

/**
 * Relative column age without "ago" (e.g. "now", "5m", "3h", "2d", "9 Nov", "9 Nov 2025").
 * Follows MentalDesk thresholds: 60s, 90m, 36h, 7d.
 */
export function formatAge(tsMs: number, nowMs = Date.now()): string {
  if (!Number.isFinite(tsMs) || tsMs <= 0) return "";
  const diffSec = Math.round((nowMs - tsMs) / 1000);
  if (diffSec < 60) return "now";
  const diffMin = Math.round(diffSec / 60);
  if (diffMin < 90) return `${diffMin}m`;
  const diffHr = Math.round(diffMin / 60);
  if (diffHr < 36) return `${diffHr}h`;
  const diffDay = Math.round(diffHr / 24);
  if (diffDay < 7) return `${diffDay}d`;
  return formatDayMonth(new Date(tsMs), new Date(nowMs).getFullYear());
}

/**
 * Relative time with "ago" (e.g. "now", "5m ago", "3h ago", "2d ago", "9 Nov").
 */
export function formatAgo(tsMs: number, nowMs = Date.now()): string {
  const age = formatAge(tsMs, nowMs);
  if (!age) return "";
  if (age === "now" || age.includes(" ")) return age;
  return `${age} ago`;
}

/**
 * Exact local timestamp: "09:30" today, "14 Nov 09:30" this year, "14 Nov 2025 09:30" otherwise.
 */
export function formatLocalAt(tsMs: number, nowMs = Date.now()): string {
  if (!Number.isFinite(tsMs) || tsMs <= 0) return "";
  const d = new Date(tsMs);
  const now = new Date(nowMs);
  const hhmm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  if (sameDay) return hhmm;
  return `${formatDayMonth(d, now.getFullYear())} ${hhmm}`;
}

/**
 * Completed/waiting duration using at most the two largest adjacent units (omitting zero second unit).
 * Examples: "45s", "5m", "4h 5m", "2d 4h", "2h".
 */
export function formatTook(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "0s";
  const totalSec = Math.floor(ms / 1000);
  if (totalSec < 60) return `${totalSec}s`;
  const totalMin = Math.floor(totalSec / 60);
  const remSec = totalSec % 60;
  if (totalMin < 60) {
    return remSec > 0 ? `${totalMin}m ${remSec}s` : `${totalMin}m`;
  }
  const totalHr = Math.floor(totalMin / 60);
  const remMin = totalMin % 60;
  if (totalHr < 24) {
    return remMin > 0 ? `${totalHr}h ${remMin}m` : `${totalHr}h`;
  }
  const totalDay = Math.floor(totalHr / 24);
  const remHr = totalHr % 24;
  return remHr > 0 ? `${totalDay}d ${remHr}h` : `${totalDay}d`;
}

/**
 * Active ticking clock: "0:08", "1:02", or "1:02:03" from one hour.
 */
export function formatRunning(ms: number): string {
  const safe = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 1000));
  const hrs = Math.floor(safe / 3600);
  const mins = Math.floor((safe % 3600) / 60);
  const secs = safe % 60;
  if (hrs > 0) {
    return `${hrs}:${pad2(mins)}:${pad2(secs)}`;
  }
  return `${mins}:${pad2(secs)}`;
}
