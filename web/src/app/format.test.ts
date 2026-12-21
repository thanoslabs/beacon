import { describe, expect, it } from "vitest";
import { formatDateTime, instantIn } from "./format";

describe("formatDateTime", () => {
  it("says the time in the zone it is asked for, and names the zone", () => {
    const at = "2026-12-01T10:12:00Z";
    expect(formatDateTime(at, { timeZone: "UTC", locale: "en-GB" })).toBe("1 Dec 2026, 10:12 UTC");
    expect(formatDateTime(at, { timeZone: "America/Toronto", locale: "en-GB" })).toMatch(/^1 Dec 2026, 05:12 (GMT-5|EST)$/);
    expect(formatDateTime(at, { timeZone: "Australia/Sydney", locale: "en-GB" })).toMatch(/^1 Dec 2026, 21:12 (GMT\+11|AEDT)$/);
  });

  it("does not show a broken time as a time", () => {
    expect(formatDateTime("not a time")).toBe("unknown time");
  });
});

describe("instantIn", () => {
  it("reads a time on the clocks of a zone, across its changes of the clock", () => {
    expect(instantIn("2026-12-24T22:00", "Europe/Berlin")).toBe("2026-12-24T21:00:00.000Z");
    expect(instantIn("2026-07-01T02:00", "Europe/Berlin")).toBe("2026-07-01T00:00:00.000Z");
    expect(instantIn("2026-07-01T02:00", "Australia/Sydney")).toBe("2026-06-30T16:00:00.000Z");
    expect(instantIn("2026-12-24T22:00", "UTC")).toBe("2026-12-24T22:00:00.000Z");
    // Berlin shows 02:30 twice on 25 October 2026: the first is taken.
    expect(instantIn("2026-10-25T02:30", "Europe/Berlin")).toBe("2026-10-25T00:30:00.000Z");
    // And skips it on 29 March: an hour later on the clock.
    expect(instantIn("2026-03-29T02:30", "Europe/Berlin")).toBe("2026-03-29T01:30:00.000Z");
  });

  it("knows nothing of a zone the browser does not", () => {
    expect(instantIn("2026-12-24T22:00", "Mars/Olympus")).toBeUndefined();
    expect(instantIn("tomorrow", "UTC")).toBeUndefined();
  });
});
