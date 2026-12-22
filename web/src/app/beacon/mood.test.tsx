import { act, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { alertKeys, pollInterval } from "../../pages/alerts/queries";
import { Home } from "../../pages/home/Home";
import { fakeApi, status } from "../../test/api";
import { alertOf } from "../../test/fixtures";
import { grace, renderApp } from "../../test/render";
import { faviconPaths, moodOf, useFavicon } from "./mood";

describe("the mood", () => {
  it.each([
    // Nothing known yet: neither asleep nor alarmed.
    [undefined, undefined, "calm"],
    [false, undefined, "sleep"],
    [false, false, "sleep"],
    [true, false, "calm"],
    [true, undefined, "calm"],
    [true, true, "fire"],
    // Paging decides even before the open alerts are known.
    [undefined, true, "fire"],
  ] as const)("with open %s and paging %s is %s", (open, paging, mood) => {
    expect(moodOf({ open, paging })).toBe(mood);
  });
});

/** The answers of the two questions the mood asks. */
function alertsAnswer(state: { open: number; paging: number }) {
  return (request: Request) => {
    const query = new URL(request.url).searchParams;
    expect(query.get("limit")).toBe("1");
    if (query.get("paging") === "true") {
      return { alerts: Array.from({ length: Math.min(1, state.paging) }, () => alertOf({ paging: true })) };
    }
    expect(query.getAll("status")).toEqual(["open"]);
    return { alerts: Array.from({ length: Math.min(1, state.open) }, () => alertOf()) };
  };
}

function face() {
  return document.querySelector("[data-mood]")?.getAttribute("data-mood");
}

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

  it("sleeps with no open alert, smiles while alerts are open, alarms during an incident, live", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const state = { open: 0, paging: 0 };
    const beacon = fakeApi({ "GET /api/v1/alerts": alertsAnswer(state) });
    const { queryClient } = renderApp(<Home />, { as: grace });

    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();
    expect(face()).toBe("sleep");

    // An alert opens: the next poll sees it, without a reload.
    state.open = 1;
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();
    expect(face()).toBe("calm");

    // Beacon pages someone about it.
    state.paging = 1;
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    expect(await screen.findByText(/^Active incident/)).toBeInTheDocument();
    expect(face()).toBe("fire");

    // Someone acknowledges it here: every view of alerts asks again at once.
    state.paging = 0;
    await act(() => queryClient.invalidateQueries({ queryKey: alertKeys.all }));
    expect(await screen.findByText("Alerts are open, and nobody is waiting to be paged.")).toBeInTheDocument();
    expect(beacon.callsTo("GET /api/v1/alerts").length).toBeGreaterThanOrEqual(8);
  });

  it("keeps the mood it knew when a refresh fails", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const beacon = fakeApi({ "GET /api/v1/alerts": alertsAnswer({ open: 1, paging: 1 }) });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText(/^Active incident/)).toBeInTheDocument();

    beacon.on({ "GET /api/v1/alerts": () => status(503, { error: "unavailable" }) });
    await act(() => vi.advanceTimersByTimeAsync(pollInterval));
    await waitFor(() => expect(beacon.calls.at(-1)?.path).toBe("/api/v1/alerts"));
    expect(screen.getByText(/^Active incident/)).toBeInTheDocument();
    expect(face()).toBe("fire");
  });

  it("works without the fire: the canvas is decoration, and the page says the mood in words", async () => {
    fakeApi({ "GET /api/v1/alerts": alertsAnswer({ open: 0, paging: 0 }) });
    renderApp(<Home />, { as: grace });
    expect(await screen.findByText("All quiet: no alert is open.")).toBeInTheDocument();
    const canvas = document.querySelector("canvas");
    expect(canvas).toHaveAttribute("aria-hidden", "true");
    expect(screen.getByRole("combobox", { name: "Search Beacon" })).toBeEnabled();
    expect(screen.getByRole("navigation", { name: "Quick filters" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Firing alerts" })).toHaveAttribute("href", "/alerts?status=firing");
    expect(screen.getByRole("link", { name: "Who is on call" })).toHaveAttribute("href", "/on-call");
    expect(screen.getByRole("link", { name: "Maintenance windows" })).toHaveAttribute("href", "/maintenance");
  });
});

function Favicon({ mood }: { mood: "sleep" | "calm" | "fire" }) {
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
    rerender(<Favicon mood="calm" />);
    expect(new URL(icon.href).pathname).toBe("/favicon.svg");
    icon.remove();
  });
});
