import { act, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { alertKeys, pollInterval } from "../../pages/alerts/queries";
import { Home } from "../../pages/home/Home";
import { fakeApi, status } from "../../test/api";
import { grace, renderApp } from "../../test/render";
import type { Mood } from "./art";
import { faviconPaths, moodOf, staleAfter, useFavicon } from "./mood";

describe("the mood", () => {
  const fresh = { failed: false, answeredAt: 1_000, askedSince: 0, now: 2_000 };
  it.each([
    ["asleep", "sleep"],
    ["calm", "calm"],
    ["alarmed", "fire"],
  ] as const)("is the face of what the API answers: %s is %s", (answer, mood) => {
    expect(moodOf({ ...fresh, data: answer })).toEqual({ mood, loading: false });
  });

  it("is being found out until the first answer, for a while", () => {
    expect(moodOf({ ...fresh, data: undefined, answeredAt: 0, askedSince: 1_000 })).toEqual({ mood: "calm", loading: true });
  });

  it("is unknown, never a guess, when the question failed or the answer is old", () => {
    expect(moodOf({ ...fresh, data: "asleep", failed: true })).toEqual({ mood: "unknown", loading: false });
    expect(moodOf({ ...fresh, data: undefined, answeredAt: 0, failed: true })).toEqual({ mood: "unknown", loading: false });
    expect(moodOf({ ...fresh, data: "asleep", now: fresh.answeredAt + staleAfter() + 1 })).toEqual({ mood: "unknown", loading: false });
    // A first question that never comes back does not keep looking for ever.
    expect(moodOf({ ...fresh, data: undefined, answeredAt: 0, askedSince: 0, now: staleAfter() + 1 })).toEqual({ mood: "unknown", loading: false });
  });

  it("judges an answer by the pace it was asked at, so a tab that comes back to view does not flash unknown", () => {
    // Asked while the tab was hidden, at a sixth of the pace, and as old as
    // a hidden tab's answer can be; the tab is in view again.
    const hidden = pollInterval * 6;
    const old = { ...fresh, data: "calm" as const, now: fresh.answeredAt + staleAfter() + 1 };
    expect(moodOf({ ...old, pace: hidden })).toEqual({ mood: "calm", loading: false });
    expect(moodOf({ ...old, pace: pollInterval })).toEqual({ mood: "unknown", loading: false });
    expect(moodOf({ ...old, pace: hidden, now: fresh.answeredAt + staleAfter(hidden) + 1 })).toEqual({ mood: "unknown", loading: false });
  });
});

function face() {
  return document.querySelector("[data-mood]")?.getAttribute("data-mood");
}

const unreachable = "Beacon cannot reach the alerts just now, so this page cannot say how things are. It keeps trying.";

describe("the home page", () => {
  let icon: HTMLLinkElement;
  beforeEach(() => {
    icon = document.createElement("link");
    icon.rel = "icon";
    icon.type = "image/svg+xml";
    icon.href = "/favicon.svg";
    document.head.append(icon);
  });
  afterEach(() => {
    icon.remove();
    vi.useRealTimers();
  });

  it("sleeps with no open alert, smiles while alerts are open, alarms during an incident, live, in one request", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const state = { mood: "asleep" };
    const beacon = fakeApi({ "GET /api/v1/mood": () => ({ mood: state.mood }) });
    const { queryClient } = renderApp(<Home />, { as: grace });

    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();
    expect(face()).toBe("sleep");

    // An alert opens: the next poll sees it, without a reload.
    state.mood = "calm";
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();
    expect(face()).toBe("calm");

    // Beacon pages someone about it: the page says so, and leads to them.
    state.mood = "alarmed";
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText(/^Active incident/)).toBeInTheDocument();
    expect(face()).toBe("fire");
    expect(screen.getByRole("link", { name: "See the alerts that are paging" })).toHaveAttribute("href", "/alerts?status=paging");

    // Someone acknowledges it here: every view of alerts asks again at once.
    state.mood = "calm";
    await act(() => queryClient.invalidateQueries({ queryKey: alertKeys.all }));
    expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();
    expect(beacon.callsTo("GET /api/v1/alerts")).toHaveLength(0);
    // One question each time.
    expect(beacon.callsTo("GET /api/v1/mood").length).toBeGreaterThanOrEqual(4);
  });

  it("says it cannot see the alerts when a refresh fails, and never that all is quiet", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const beacon = fakeApi({ "GET /api/v1/mood": { mood: "asleep" } });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();

    beacon.on({ "GET /api/v1/mood": () => status(503, { error: "unavailable" }) });
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText(unreachable)).toBeInTheDocument();
    expect(screen.queryByText("All quiet: no alert is open.")).not.toBeInTheDocument();
    expect(face()).toBe("unknown");

    // It answers again: the face comes back.
    beacon.on({ "GET /api/v1/mood": { mood: "asleep" } });
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();
  });

  it("does not look at the alerts for ever when the first question fails", async () => {
    fakeApi({ "GET /api/v1/mood": () => status(503, { error: "unavailable" }) });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText(unreachable)).toBeInTheDocument();
    expect(face()).toBe("unknown");
  });

  it("says it cannot see the alerts when the answers stop coming", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const beacon = fakeApi({ "GET /api/v1/mood": { mood: "calm" } });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();

    // Every question from now on hangs.
    beacon.on({ "GET /api/v1/mood": () => new Promise(() => undefined) });
    await act(() => vi.advanceTimersByTimeAsync(staleAfter() + 2 * pollInterval));
    expect(await screen.findByText(unreachable)).toBeInTheDocument();
    expect(face()).toBe("unknown");
  });

  it("does not flash unknown when a hidden tab comes back to view before its next answer", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    try {
      const beacon = fakeApi({ "GET /api/v1/mood": { mood: "calm" } });
      renderApp(<Home />, { as: grace });
      expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();

      // The hidden tab asks seldom; its last answer grows older than a tab
      // in view would allow, and the question it asks on return is slow.
      beacon.on({ "GET /api/v1/mood": () => new Promise(() => undefined) });
      // Older than three questions in view (staleAfter in view), younger
      // than three hidden ones.
      await act(() => vi.advanceTimersByTimeAsync(4 * pollInterval));
      visibility.mockReturnValue("visible");
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(pollInterval);
      });
      expect(face()).toBe("calm");
      expect(screen.queryByText(unreachable)).not.toBeInTheDocument();
    } finally {
      visibility.mockRestore();
    }
  });

  it("works without the fire: the canvas is decoration, and the page says the mood in words", async () => {
    fakeApi({ "GET /api/v1/mood": { mood: "asleep" } });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();
    const canvas = document.querySelector("canvas");
    expect(canvas).toHaveAttribute("aria-hidden", "true");
    expect(screen.getByRole("combobox", { name: "Search Beacon" })).toBeEnabled();
    expect(screen.getByRole("navigation", { name: "Quick filters" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Paging now" })).toHaveAttribute("href", "/alerts?status=paging");
    expect(screen.getByRole("link", { name: "Firing alerts" })).toHaveAttribute("href", "/alerts?status=firing");
    expect(screen.getByRole("link", { name: "Who is on call" })).toHaveAttribute("href", "/on-call");
    expect(screen.getByRole("link", { name: "Maintenance windows" })).toHaveAttribute("href", "/maintenance");
  });
});

function Favicon({ mood }: { mood: Mood }) {
  useFavicon(mood);
  return null;
}

describe("the favicon", () => {
  it("shows the face of the mood", () => {
    const icon = document.createElement("link");
    icon.rel = "icon";
    icon.type = "image/svg+xml";
    icon.href = "/favicon.svg";
    document.head.append(icon);
    const { rerender } = renderApp(<Favicon mood="fire" />);
    expect(new URL(icon.href).pathname).toBe(faviconPaths.fire);
    rerender(<Favicon mood="sleep" />);
    expect(new URL(icon.href).pathname).toBe(faviconPaths.sleep);
    rerender(<Favicon mood="unknown" />);
    expect(new URL(icon.href).pathname).toBe(faviconPaths.unknown);
    rerender(<Favicon mood="calm" />);
    expect(new URL(icon.href).pathname).toBe("/favicon.svg");
    icon.remove();
  });

  it("is the plain one again once the frame goes, as at sign-out", () => {
    const icon = document.createElement("link");
    icon.rel = "icon";
    icon.type = "image/svg+xml";
    icon.href = "/favicon.svg";
    document.head.append(icon);
    const { unmount } = renderApp(<Favicon mood="fire" />);
    expect(new URL(icon.href).pathname).toBe(faviconPaths.fire);
    unmount();
    expect(new URL(icon.href).pathname).toBe("/favicon.svg");
    icon.remove();
  });
});
