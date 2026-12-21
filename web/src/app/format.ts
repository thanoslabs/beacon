// How times are written. Everything is shown in the viewer's own zone unless
// a zone is given, as on the pages of a schedule, which has one of its own.

export interface ZoneOptions {
  /** An IANA zone such as Europe/London; the viewer's own when absent. */
  timeZone?: string;
  locale?: string;
}

/** "1 Dec 2026, 10:12 GMT": a date, a time and the zone it is said in. */
export function formatDateTime(value: string | Date, { timeZone, locale }: ZoneOptions = {}): string {
  const date = typeof value === "string" ? new Date(value) : value;
  if (Number.isNaN(date.getTime())) {
    return "unknown time";
  }
  return new Intl.DateTimeFormat(locale, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    timeZoneName: "short",
    timeZone,
  }).format(date);
}

/** The zone the viewer's device is set to, such as America/Toronto. */
export function viewerZone(): string {
  return Intl.DateTimeFormat().resolvedOptions().timeZone;
}

/**
 * How long ago, or how far ahead: "3 min ago", "in 2 hr". Under a minute is
 * "just now", so that a page that is watched does not count seconds.
 */
export function formatRelative(value: string | Date, now: Date, locale?: string): string {
  const date = typeof value === "string" ? new Date(value) : value;
  const seconds = Math.round((date.getTime() - now.getTime()) / 1000);
  if (Number.isNaN(seconds)) {
    return "unknown time";
  }
  const size = Math.abs(seconds);
  if (size < 60) {
    return seconds > 0 ? "in under a minute" : "just now";
  }
  const format = new Intl.RelativeTimeFormat(locale, { numeric: "always", style: "short" });
  if (size < 3600) {
    return format.format(Math.trunc(seconds / 60), "minute");
  }
  if (size < 86_400) {
    return format.format(Math.trunc(seconds / 3600), "hour");
  }
  return format.format(Math.trunc(seconds / 86_400), "day");
}

/**
 * The instant at which the clocks of a zone show a date and time typed in a
 * datetime-local field, such as "2026-12-24T22:00", as the API takes it.
 * A time that the zone skips when its clocks go forward is taken as the
 * same time on the clock an hour later, and a time it shows twice as the
 * first of the two. undefined when the zone is not one the browser knows.
 */
export function instantIn(local: string, timeZone: string): string | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/.exec(local);
  if (match === null) {
    return undefined;
  }
  const [year, month, day, hour, minute, second] = match.slice(1).map((part: string | undefined) => (part === undefined ? 0 : Number(part))) as [number, number, number, number, number, number];
  let parts: Intl.DateTimeFormat;
  try {
    parts = new Intl.DateTimeFormat("en-US", { timeZone, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric" });
  } catch {
    return undefined;
  }
  // How far the zone's clock is ahead of UTC at an instant.
  const offset = (instant: number) => {
    const fields = Object.fromEntries(parts.formatToParts(new Date(instant)).map((part) => [part.type, part.value]));
    return Date.UTC(Number(fields.year), Number(fields.month) - 1, Number(fields.day), Number(fields.hour), Number(fields.minute), Number(fields.second)) - Math.floor(instant / 1000) * 1000;
  };
  const wall = Date.UTC(year, month - 1, day, hour, minute, second);
  // The offset a little before and after the time: they differ only near a
  // change of the clock. The earlier of the instants that fit is the first
  // of a time shown twice; when neither fits, the clock skipped the time.
  const before = offset(wall - 86_400_000);
  const after = offset(wall + 86_400_000);
  const fits = [wall - before, wall - after].filter((instant) => offset(instant) === wall - instant);
  const instant = fits.length > 0 ? Math.min(...fits) : wall - before;
  return new Date(instant).toISOString();
}
