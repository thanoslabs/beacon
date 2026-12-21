import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Route, Routes } from "react-router";
import { describe, expect, it } from "vitest";
import { fakeApi, status } from "../../test/api";
import { alertOf, users } from "../../test/fixtures";
import { grace, renderApp } from "../../test/render";
import { MaintenanceList } from "./MaintenanceList";
import { NewMaintenance } from "./NewMaintenance";

const patching = {
  id: "8d6e7c55-7f0b-4bd6-a1a4-5b1f2a9a0c21",
  name: null,
  matchers: [{ label: "service", operator: "=", value: "database" }],
  starts_at: "2026-12-01T22:00:00Z",
  ends_at: "2026-12-01T23:00:00Z",
  repeat: null,
  repeat_until: null,
  time_zone: "UTC",
  reason: "patching the database",
  provisioned: false,
  created_by: "ada@example.com",
  created_by_token: null,
  created_at: "2026-12-01T12:00:00Z",
  ended_at: null,
  state: "active",
  occurrence: { starts_at: "2026-12-01T22:00:00Z", ends_at: "2026-12-01T23:00:00Z" },
};

const ofTheFiles = {
  ...patching,
  id: null,
  name: "weekly-backups",
  reason: "the weekly backup",
  repeat: "weekly",
  time_zone: "Europe/Berlin",
  provisioned: true,
  created_by: null,
  created_at: null,
  state: "pending",
};

function pages(at = "/maintenance") {
  return renderApp(
    <Routes>
      <Route path="/maintenance" element={<MaintenanceList />} />
      <Route path="/maintenance/new" element={<NewMaintenance />} />
    </Routes>,
    { as: grace, at },
  );
}

describe("the list of maintenance windows", () => {
  it("shows what each window matches, when, why and by whom", async () => {
    fakeApi({ "GET /api/v1/users": users, "GET /api/v1/maintenance-windows": { maintenance_windows: [patching, ofTheFiles] } });
    pages();

    const rows = await within(await screen.findByRole("list", { name: "Maintenance windows" })).findAllByRole("listitem", { name: "" });
    const first = rows.find((row) => row.textContent.includes("patching the database"))!;
    expect(first).toHaveTextContent("Active");
    expect(first).toHaveTextContent('service="database"');
    expect(await within(first).findByText(/Created by Ada Example/)).toBeInTheDocument();
    const second = rows.find((row) => row.textContent.includes("the weekly backup"))!;
    expect(second).toHaveTextContent("Pending");
    expect(second).toHaveTextContent("weekly-backups");
    expect(second).toHaveTextContent("Every week, at the same time of day in Europe/Berlin");
  });

  it("offers no control over a window of the configuration files", async () => {
    fakeApi({ "GET /api/v1/users": users, "GET /api/v1/maintenance-windows": { maintenance_windows: [ofTheFiles] } });
    pages();

    const row = (await screen.findByText("the weekly backup")).closest("li")!;
    expect(row).toHaveTextContent("Managed in the configuration files");
    expect(within(row).queryByRole("button")).not.toBeInTheDocument();
  });

  it("asks for the ended ones only when told to, and offers nothing to do with them", async () => {
    const beacon = fakeApi({ "GET /api/v1/users": users, "GET /api/v1/maintenance-windows": { maintenance_windows: [] } });
    const user = userEvent.setup();
    pages();

    expect(await screen.findByText("No maintenance window is active or pending")).toBeInTheDocument();
    expect(beacon.callsTo("GET /api/v1/maintenance-windows")[0]?.search.has("ended")).toBe(false);

    beacon.on({ "GET /api/v1/maintenance-windows": { maintenance_windows: [{ ...patching, state: "ended", ended_at: "2026-12-01T22:30:00Z", occurrence: null }] } });
    await user.click(screen.getByLabelText("Also show windows that have ended"));
    expect(await screen.findByText("Ended")).toBeInTheDocument();
    expect(beacon.callsTo("GET /api/v1/maintenance-windows").at(-1)?.search.get("ended")).toBe("true");
    expect(screen.queryByRole("button", { name: /End the maintenance window/ })).not.toBeInTheDocument();
  });

  it("ends a window only after it was confirmed", async () => {
    const beacon = fakeApi({ "GET /api/v1/users": users, "GET /api/v1/maintenance-windows": { maintenance_windows: [patching] }, [`DELETE /api/v1/maintenance-windows/${patching.id}`]: () => status(204) });
    const user = userEvent.setup();
    pages();

    await user.click(await screen.findByRole("button", { name: "End the maintenance window: patching the database" }));
    let dialog = screen.getByRole("dialog", { name: "End this maintenance window?" });
    expect(dialog).toHaveTextContent("page at once");
    await user.click(within(dialog).getByRole("button", { name: "Keep it" }));
    expect(beacon.callsTo(`DELETE /api/v1/maintenance-windows/${patching.id}`)).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: "End the maintenance window: patching the database" }));
    dialog = screen.getByRole("dialog", { name: "End this maintenance window?" });
    beacon.on({ "GET /api/v1/maintenance-windows": { maintenance_windows: [] } });
    await user.click(within(dialog).getByRole("button", { name: "End the window" }));
    expect(await screen.findByText("No maintenance window is active or pending")).toBeInTheDocument();
    expect(beacon.callsTo(`DELETE /api/v1/maintenance-windows/${patching.id}`)).toHaveLength(1);
  });

  it("shows what a window says as text", async () => {
    fakeApi({ "GET /api/v1/users": users, "GET /api/v1/maintenance-windows": { maintenance_windows: [{ ...patching, reason: "<img src=x onerror=alert(1)>", matchers: [{ label: "<b>x</b>", operator: "=", value: "<script>1</script>" }] }] } });
    const { container } = pages();
    expect(await screen.findByText("<img src=x onerror=alert(1)>")).toBeInTheDocument();
    expect(container.querySelector("img, script, b")).toBeNull();
  });
});

describe("a new maintenance window", () => {
  it("previews the open alerts it would keep quiet, as Beacon matches them", async () => {
    const matching = alertOf({ labels: { alertname: "DiskFull", service: "database" } });
    fakeApi({ "POST /api/v1/silences/preview": { alerts: [matching], total: 1, complete: true } });
    const user = userEvent.setup();
    pages("/maintenance/new");

    await user.type(screen.getByLabelText("Value of matcher 1"), "DiskFull");
    const preview = screen.getByRole("region", { name: "Open alerts this would keep quiet now" });
    expect(await within(preview).findByText("1 open alert matches.")).toBeInTheDocument();
    expect(within(preview).getByRole("link", { name: "DiskFull" })).toHaveAttribute("href", `/alerts/${matching.id}`);
  });

  it("creates a window that happens once, and goes back to the list", async () => {
    const beacon = fakeApi({
      "GET /api/v1/users": users,
      "GET /api/v1/maintenance-windows": { maintenance_windows: [patching] },
      "POST /api/v1/silences/preview": { alerts: [], total: 0, complete: true },
      "POST /api/v1/maintenance-windows": () => status(201, patching),
    });
    const user = userEvent.setup();
    pages("/maintenance/new");

    await user.clear(screen.getByLabelText("Label of matcher 1"));
    await user.type(screen.getByLabelText("Label of matcher 1"), "service");
    await user.type(screen.getByLabelText("Value of matcher 1"), "database");
    await user.selectOptions(screen.getByLabelText("For how long"), "1h");
    await user.type(screen.getByLabelText("Why"), "patching the database");
    expect(screen.queryByLabelText("Time zone of the occurrences")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create the window" }));

    expect(await screen.findByRole("heading", { level: 1, name: "Maintenance windows" })).toBeInTheDocument();
    expect(beacon.callsTo("POST /api/v1/maintenance-windows")[0]?.body).toEqual({
      matchers: [{ label: "service", operator: "=", value: "database" }],
      duration: "1h",
      repeat: null,
      reason: "patching the database",
    });
  });

  it("reads the times of a window that repeats on the clocks of its zone", async () => {
    const beacon = fakeApi({
      "GET /api/v1/users": users,
      "GET /api/v1/maintenance-windows": { maintenance_windows: [] },
      "POST /api/v1/silences/preview": { alerts: [], total: 0, complete: true },
      "POST /api/v1/maintenance-windows": () => status(201, patching),
    });
    const user = userEvent.setup();
    pages("/maintenance/new");

    await user.type(screen.getByLabelText("Value of matcher 1"), "BackupRunning");
    // A time typed for a window that happens once is not taken to mean
    // another moment when the window becomes one that repeats.
    await user.type(screen.getByLabelText("Starts"), "2026-12-24T09:00");
    await user.selectOptions(screen.getByLabelText("Happens"), "daily");
    expect(screen.getByLabelText("Starts")).toHaveValue("");
    const zone = screen.getByLabelText("Time zone of the occurrences");
    await user.clear(zone);
    await user.type(zone, "Europe/Berlin");
    expect(screen.getByText(/Times are on the clocks of Europe\/Berlin/)).toBeInTheDocument();
    await user.type(screen.getByLabelText("Starts"), "2026-12-24T02:00");
    await user.type(screen.getByLabelText("Repeats until"), "2027-03-31T02:00");
    await user.type(screen.getByLabelText("Why"), "backups");
    await user.click(screen.getByRole("button", { name: "Create the window" }));

    expect(await screen.findByRole("heading", { level: 1, name: "Maintenance windows" })).toBeInTheDocument();
    expect(beacon.callsTo("POST /api/v1/maintenance-windows")[0]?.body).toMatchObject({
      // 02:00 in Berlin, whatever the zone of the device; the end of March is in summer time.
      starts_at: "2026-12-24T01:00:00.000Z",
      repeat_until: "2027-03-31T00:00:00.000Z",
      repeat: "daily",
      time_zone: "Europe/Berlin",
    });
  });

  it("sends a weekly window with its zone, and marks the field that Beacon refuses", async () => {
    const beacon = fakeApi({
      "POST /api/v1/silences/preview": { alerts: [], total: 0, complete: true },
      "POST /api/v1/maintenance-windows": () => status(400, { error: "is not a time zone", field: "time_zone" }),
    });
    const user = userEvent.setup();
    pages("/maintenance/new");

    await user.type(screen.getByLabelText("Value of matcher 1"), "BackupRunning");
    await user.selectOptions(screen.getByLabelText("Happens"), "weekly");
    const zone = screen.getByLabelText("Time zone of the occurrences");
    await user.clear(zone);
    await user.type(zone, "Mars/Olympus");
    // A zone the browser does not know: the time is read on the device's
    // clock, and Beacon refuses the zone.
    await user.type(screen.getByLabelText("Starts"), "2026-12-24T22:00");
    await user.type(screen.getByLabelText("Why"), "backups");
    await user.click(screen.getByRole("button", { name: "Create the window" }));

    expect(await within(screen.getByRole("form", { name: "New maintenance window" })).findByRole("alert")).toHaveTextContent("is not a time zone");
    expect(zone).toHaveAttribute("aria-invalid", "true");
    await waitFor(() =>
      expect(beacon.callsTo("POST /api/v1/maintenance-windows")[0]?.body).toEqual({
        matchers: [{ label: "alertname", operator: "=", value: "BackupRunning" }],
        starts_at: "2026-12-25T03:00:00.000Z",
        duration: "2h",
        repeat: "weekly",
        time_zone: "Mars/Olympus",
        reason: "backups",
      }),
    );
  });
});
