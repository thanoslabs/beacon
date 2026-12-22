import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router";
import { fakeApi, status } from "../../test/api";
import { alertOf, eventOf, userActor } from "../../test/fixtures";
import { ada, grace, renderApp } from "../../test/render";
import { AlertDetail } from "./AlertDetail";

function detail(id: string, as = grace) {
  return renderApp(
    <Routes>
      <Route path="/alerts/:id" element={<AlertDetail />} />
    </Routes>,
    { as, at: `/alerts/${id}` },
  );
}

function groupOf(alerts: ReturnType<typeof alertOf>[]) {
  return {
    id: alerts[0]!.group_id,
    status: "open",
    labels: { alertname: "DiskFull" },
    team: "platform",
    routing_rule: null,
    escalation_policy: "platform",
    created_at: "2026-12-01T10:12:00Z",
    notified_at: "2026-12-01T10:12:01Z",
    resolved_at: null,
    alerts,
    actions: ["acknowledge", "snooze", "resolve"],
  };
}

describe("the page of an alert", () => {
  it("shows what the alert says, what was decided for it and what happened", async () => {
    const alert = alertOf({
      labels: { alertname: "DiskFull", host: "db1", severity: "critical" },
      annotations: { summary: "Disk is full on db1", runbook_url: "https://runbooks.example.com/disk" },
      links: { generator: "https://prometheus.example.com/graph?g0.expr=up" },
      service: "postgres",
      routing_rule: "database",
    });
    const sibling = alertOf({ labels: { alertname: "DiskFull", host: "db2" }, group_id: alert.group_id, status: "acknowledged" });
    fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert, sibling]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: {
        events: [
          eventOf("fired", { alert_id: alert.id, actor: { type: "source", id: "s1", name: null, provider: null, external_id: null } }),
          eventOf("escalated", { data: { policy: "platform", step: 1, steps: 2, pass: 1, passes: 2, timeout: "5m", notified: [{ target: "schedule platform-primary", name: "Ada Example", integration: "email" }], skipped: [] } }),
          eventOf("acknowledged", { alert_id: alert.id, actor: userActor("Ada Example", "slack") }),
          eventOf("something_new"),
        ],
      },
    });
    detail(alert.id);

    expect(await screen.findByRole("heading", { level: 1, name: "DiskFull" })).toBeInTheDocument();
    const about = screen.getByRole("region", { name: "About" });
    expect(within(about).getByText("postgres")).toBeInTheDocument();
    expect(within(about).getByText("database")).toBeInTheDocument();

    const labels = screen.getByRole("region", { name: "Labels" });
    expect(within(labels).getByText("host")).toBeInTheDocument();
    expect(within(labels).getByText("db1")).toBeInTheDocument();

    // A web address in an annotation is a link that leaves no trace.
    const runbook = within(screen.getByRole("region", { name: "Annotations" })).getByRole("link", { name: "https://runbooks.example.com/disk" });
    expect(runbook).toHaveAttribute("href", "https://runbooks.example.com/disk");
    expect(runbook).toHaveAttribute("rel", "noopener noreferrer");
    expect(within(screen.getByRole("region", { name: "Links" })).getByRole("link", { name: "Open at the source" })).toHaveAttribute("href", "https://prometheus.example.com/graph?g0.expr=up");

    const group = await screen.findByRole("region", { name: "Group" });
    expect(await within(group).findByText("platform")).toBeInTheDocument();
    expect(within(group).getByRole("link", { name: "DiskFull" })).toHaveAttribute("href", `/alerts/${sibling.id}`);

    const timeline = within(screen.getByRole("region", { name: "Timeline" }));
    const entries = (await timeline.findAllByRole("listitem")).map((entry) => entry.querySelector(".timeline-title")?.textContent);
    expect(entries).toEqual(["Started firing", "Escalation step 1 of 2, round 1 of 2 of the policy platform", "Acknowledged by Ada Example, from Slack", "something_new"]);
    expect(timeline.getByText("Notified Ada Example (schedule platform-primary) through email")).toBeInTheDocument();
  });

  it("acts on the alert, and shows the state it is in afterwards", async () => {
    const alert = alertOf();
    const beacon = fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: { events: [] },
      [`POST /api/v1/alerts/${alert.id}/acknowledge`]: () => {
        const acknowledged = { ...alert, status: "acknowledged", acknowledged_at: "2026-12-01T10:14:00Z", actions: ["snooze", "resolve"] };
        beacon.on({ [`GET /api/v1/alerts/${alert.id}`]: acknowledged });
        return acknowledged;
      },
    });
    const user = userEvent.setup();
    detail(alert.id);

    await user.click(await screen.findByRole("button", { name: "Acknowledge DiskFull" }));
    expect(await screen.findByText("Acknowledged", { selector: ".badge" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Acknowledge DiskFull" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Resolve DiskFull" })).toBeInTheDocument();
    expect(await screen.findByText("This is the only alert of its group.")).toBeInTheDocument();
  });

  it("says that a maintenance window keeps the alert quiet, and why", async () => {
    const alert = alertOf({ maintenance: { id: null, name: "weekly-backups", reason: "the weekly backup", ends_at: "2026-12-01T23:00:00Z" } });
    fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: { events: [eventOf("notification_in_maintenance", { data: { window: "weekly-backups", reason: "the weekly backup", until: "2026-12-01T23:00:00Z" } })] },
    });
    detail(alert.id);

    expect(await screen.findByText("In maintenance", { selector: ".badge" })).toBeInTheDocument();
    const notice = screen.getByText(/A maintenance window keeps this alert quiet/);
    expect(notice).toHaveTextContent("The window weekly-backups: the weekly backup");
    expect(within(notice).getByRole("link", { name: "Maintenance windows" })).toHaveAttribute("href", "/maintenance");
    expect(await screen.findByText(/Kept quiet by the maintenance window weekly-backups/)).toBeInTheDocument();
  });

  it("says which alert inhibits it, with a link to it", async () => {
    const alert = alertOf({ inhibited_by: { alert_id: "20000000-0000-4000-8000-000000000009", alertname: "HostDown", rule: "host-down" } });
    fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: { events: [eventOf("notification_inhibited", { data: { rule: "host-down", source_alert_id: "20000000-0000-4000-8000-000000000009", source_alertname: "HostDown" } })] },
    });
    detail(alert.id);

    expect(await screen.findByText("Inhibited", { selector: ".badge" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "The alert HostDown" })).toHaveAttribute("href", "/alerts/20000000-0000-4000-8000-000000000009");
    expect(screen.getByText(/by the inhibition rule host-down/)).toBeInTheDocument();
    expect(await screen.findByText(/Held back by the alert HostDown, which inhibits it/)).toBeInTheDocument();
  });

  it("never turns what an alert says into markup or into a link that runs a script", async () => {
    const alert = alertOf({
      labels: { alertname: "<svg onload=alert(1)>", "<b>key</b>": '"><img src=x onerror=alert(1)>' },
      annotations: { summary: "<a href='javascript:alert(1)'>click</a>", runbook_url: "javascript:alert(document.cookie)", dashboard: "data:text/html,<script>alert(1)</script>" },
      links: { generator: "javascript:alert(1)", dashboard: "https://grafana.example.com/d/abc" },
    });
    fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: {
        events: [eventOf("acknowledged", { actor: userActor("<img src=x onerror=alert(1)>") }), eventOf("notification_failed", { data: { destination: "<script>1</script>", error: "<b>x</b>" } })],
      },
    });
    const { container } = detail(alert.id);

    expect(await screen.findByRole("heading", { level: 1, name: "<svg onload=alert(1)>" })).toBeInTheDocument();
    await screen.findByText("Acknowledged by <img src=x onerror=alert(1)>");
    expect(screen.getByText('"><img src=x onerror=alert(1)>')).toBeInTheDocument();
    expect(container.querySelector("svg, img, script, b")).toBeNull();

    // Only the one web address is a link out of Beacon.
    const outside = Array.from(container.querySelectorAll("a")).filter((a) => !a.getAttribute("href")?.startsWith("/"));
    expect(outside.map((a) => a.getAttribute("href"))).toEqual(["https://grafana.example.com/d/abc"]);
    expect(container.querySelectorAll('a[href^="javascript:" i], a[href^="data:" i]')).toHaveLength(0);
    expect(screen.getByText("javascript:alert(document.cookie)")).toBeInTheDocument();
    expect(screen.getByText("(not a web address)")).toBeInTheDocument();
  });

  it("shows the notes, adds one, and lets only the author change theirs", async () => {
    const alert = alertOf();
    const note = (over: Record<string, unknown>) => ({
      id: "n0",
      group_id: alert.group_id,
      alert_id: alert.id,
      body: "",
      author: { type: "user", id: grace.id, name: "Grace Example", provider: null },
      created_at: "2026-12-01T10:13:00Z",
      edited_at: null,
      actions: [],
      ...over,
    });
    const mine = note({ id: "n1", body: "Rebooting db1\n<img src=x onerror=alert(1)>", actions: ["edit", "delete"] });
    const theirs = note({ id: "n2", alert_id: null, body: "Rack 4 lost power", author: { type: "user", id: "other", name: "Ada Example", provider: "slack" }, edited_at: "2026-12-01T10:15:00Z" });
    const beacon = fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: {
        events: [eventOf("note_added", { alert_id: alert.id, actor: userActor("Grace Example"), data: { note_id: "n1" } }), eventOf("note_added", { data: { note_id: "gone" } }), eventOf("note_edited", { data: { note_id: "n1", purged: true } }), eventOf("note_deleted", { data: { note_id: "gone", was: "Old text" } })],
      },
      [`GET /api/v1/alerts/${alert.id}/notes`]: { notes: [mine, theirs] },
      [`POST /api/v1/alerts/${alert.id}/notes`]: () => status(400, { error: "a note is 1 to 2000 characters", field: "body" }),
      [`DELETE /api/v1/notes/n1`]: () => status(204),
    });
    const user = userEvent.setup();
    const { container } = detail(alert.id);

    const notes = await screen.findByRole("region", { name: "Notes" });
    const entries = await within(notes).findAllByRole("listitem");
    expect(entries).toHaveLength(2);
    expect(within(entries[0]!).getByText("Rebooting db1 <img src=x onerror=alert(1)>", { normalizer: (text) => text.replace(/\s+/g, " ") })).toBeInTheDocument();
    expect(container.querySelector("img")).toBeNull();
    expect(within(entries[1]!).getByText("Ada Example, from Slack")).toBeInTheDocument();
    expect(within(entries[1]!).getByText(/about the whole group/)).toBeInTheDocument();
    expect(within(entries[1]!).getByText(/edited/)).toBeInTheDocument();
    // Only the author is offered to change a note.
    expect(within(entries[0]!).getByRole("button", { name: "Edit the note of Grace Example" })).toBeInTheDocument();
    expect(within(entries[1]!).queryByRole("button")).toBeNull();

    // The timeline shows the text of a note, and that one was deleted.
    const timeline = within(screen.getByRole("region", { name: "Timeline" }));
    expect(await timeline.findByText("Note by Grace Example")).toBeInTheDocument();
    expect(timeline.getByText("This note was deleted.")).toBeInTheDocument();
    // It keeps what a delete replaced, unless an admin purged it, and only
    // an admin is offered to purge.
    expect(timeline.getByText("Was: Old text")).toBeInTheDocument();
    expect(timeline.getByText("An admin purged the text it replaced.")).toBeInTheDocument();
    expect(timeline.queryByRole("button", { name: /Purge/ })).toBeNull();

    // A refusal is the API's, and marks the field.
    await user.type(within(notes).getByLabelText("Add a note"), "  ");
    await user.click(within(notes).getByRole("button", { name: "Add the note" }));
    expect(await within(notes).findByText("a note is 1 to 2000 characters")).toBeInTheDocument();
    expect(within(notes).getByLabelText("Add a note")).toHaveAttribute("aria-invalid", "true");
    expect(beacon.callsTo(`POST /api/v1/alerts/${alert.id}/notes`)[0]?.body).toEqual({ body: "  " });

    // A note on the whole group goes to the group.
    beacon.on({ [`POST /api/v1/alert-groups/${alert.group_id}/notes`]: () => status(201, note({ id: "n3", alert_id: null, body: "x" })) });
    await user.clear(within(notes).getByLabelText("Add a note"));
    await user.type(within(notes).getByLabelText("Add a note"), "Facilities are on it");
    await user.click(within(notes).getByLabelText("About the whole group, not only this alert"));
    await user.click(within(notes).getByRole("button", { name: "Add the note" }));
    await vi.waitFor(() => expect(beacon.callsTo(`POST /api/v1/alert-groups/${alert.group_id}/notes`)[0]?.body).toEqual({ body: "Facilities are on it" }));

    // Deleting asks first.
    await user.click(within(entries[0]!).getByRole("button", { name: "Delete the note of Grace Example" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete this note?" });
    expect(beacon.callsTo("DELETE /api/v1/notes/n1")).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Delete the note" }));
    await vi.waitFor(() => expect(beacon.callsTo("DELETE /api/v1/notes/n1")).toHaveLength(1));
  });

  it("lets an admin delete anybody's note and purge what the timeline kept", async () => {
    const alert = alertOf();
    const theirs = {
      id: "n2",
      group_id: alert.group_id,
      alert_id: alert.id,
      body: "the password is hunter2",
      author: { type: "user", id: grace.id, name: "Grace Example", provider: null },
      created_at: "2026-12-01T10:13:00Z",
      edited_at: null,
      actions: ["delete", "purge"],
    };
    const beacon = fakeApi({
      [`GET /api/v1/alerts/${alert.id}`]: alert,
      [`GET /api/v1/alert-groups/${alert.group_id}`]: groupOf([alert]),
      [`GET /api/v1/alerts/${alert.id}/timeline`]: { events: [eventOf("note_deleted", { data: { note_id: "gone", was: "another secret" } })] },
      [`GET /api/v1/alerts/${alert.id}/notes`]: { notes: [theirs] },
      [`POST /api/v1/notes/n2/purge`]: () => status(204),
      [`POST /api/v1/notes/gone/purge`]: () => status(204),
    });
    const user = userEvent.setup();
    detail(alert.id, ada);

    const notes = await screen.findByRole("region", { name: "Notes" });
    const entry = (await within(notes).findAllByRole("listitem"))[0]!;
    expect(within(entry).queryByRole("button", { name: /Edit/ })).toBeNull();
    expect(within(entry).getByRole("button", { name: "Delete the note of Grace Example" })).toBeInTheDocument();
    await user.click(within(entry).getByRole("button", { name: "Purge the note of Grace Example" }));
    let dialog = await screen.findByRole("dialog", { name: "Purge this note?" });
    expect(beacon.callsTo("POST /api/v1/notes/n2/purge")).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Purge the note" }));
    await vi.waitFor(() => expect(beacon.callsTo("POST /api/v1/notes/n2/purge")).toHaveLength(1));

    // A deleted note is purged from the timeline, where its text is.
    const timeline = within(screen.getByRole("region", { name: "Timeline" }));
    await user.click(await timeline.findByRole("button", { name: "Purge the deleted note and its earlier texts" }));
    dialog = await screen.findByRole("dialog", { name: "Purge this note?" });
    expect(within(dialog).getByText("another secret")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Purge the note" }));
    await vi.waitFor(() => expect(beacon.callsTo("POST /api/v1/notes/gone/purge")).toHaveLength(1));
  });

  it("says when there is no such alert", async () => {
    fakeApi({ "GET /api/v1/alerts/nope": () => status(404, { error: "no such alert" }) });
    detail("nope");
    expect(await screen.findByRole("heading", { level: 1, name: "No such alert" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "All alerts" })).toHaveAttribute("href", "/alerts");
  });
});
