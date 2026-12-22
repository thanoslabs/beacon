---
title: Maintenance windows
tags: [processing, reference]
date: 2026-12-21
---

A maintenance window is planned quiet: while it lasts, the alerts whose labels match it are received, stored and shown, marked as in maintenance, and page nobody. An alert that still fires when the window ends pages then. A window happens once, or every day or every week at the same time of day, such as the patching of the database every Tuesday from 02:00 to 04:00.

Windows come from two places:

- **The configuration files** (`maintenance_windows`), for work that is part of how things run. Such a window is read-only in the web interface and the API: change the files and reload to change or end it.
- **The [[web#Maintenance windows|web interface]] or the API**, for work that someone plans. Members and admins alike create and end them.

A window differs from a [[silences|silence]] in what it is for. A silence is a reaction, for a problem that is known; a window is a plan, can repeat, and is shown on every alert it covers so that whoever looks knows why nobody was paged. Both keep Beacon quiet in the same way, and an alert that either covers stays quiet until neither does.

## What a window is

| Part | Meaning |
|---|---|
| Matchers | Conditions on labels, as for a silence. An alert is in maintenance when **all** of them match. |
| Start | When the first occurrence begins. |
| End or duration | When the first occurrence ends, or how long it lasts. |
| Repeat | Nothing for a window that happens once; `daily` or `weekly` for one that repeats. Each occurrence begins at the time of day the first began, and ends at the time of day it ended, in the window's zone. |
| Repeat until | For a window that repeats: the last moment at which an occurrence may begin. Without it the window repeats until it is ended. |
| Time zone | The IANA zone in which a repeating window keeps its time of day, such as `Europe/Berlin`. UTC by default. A window from 02:00 to 04:00 in Berlin is at 02:00 Berlin time in winter and in summer, on the night the clocks change too: an occurrence that spans the change ends at 04:00 on the clock, and so lasts an hour more or less. |
| Reason | Why. Required; shown beside every alert the window keeps quiet. |
| Author | Who created it, for a window of the API: the signed-in user or the API token. |

The matchers follow the rules of a silence ([[silences#What a silence is]]): exact values and anchored RE2 patterns, a label that an alert lacks counts as empty, and at least one matcher must not match an empty value. An occurrence of a window that repeats must be shorter than its period: under a day for `daily`, under a week for `weekly`. A window that happens once may last at most a year.

A window is `active` during an occurrence, `pending` before one, and `ended` once it has no occurrence to come or was ended.

## What a window does

Beacon looks at windows where it looks at silences: when it is about to notify about an alert group ([[notifications#Groups]]) and before each step of an escalation ([[escalation]]). An alert is in maintenance at that moment when an occurrence in force matches its labels.

| Situation | What happens |
|---|---|
| An alert arrives during a window | It is stored, `firing`, in its group, and shown in the web interface and the API with the window. It pages nobody. When that leaves the group with nothing to tell, the group's timeline gets a `notification_in_maintenance` event that names the window, its reason and when it ends. |
| Some alerts of a group are in maintenance and some are not | The group is told about with the alerts that are not. The others are left out of the message. |
| An alert resolves during the window | Nothing is sent. Nobody was told that it fired. |
| The occurrence ends, or the window is ended, and the alert still fires | It is news now: its group is told, and its escalation starts, as if it had just fired. An ended window takes effect at once. |
| An escalation is under way when a window begins that covers all its alerts | The next step waits for the end of the occurrence, then runs. |
| A recurring [[summaries|summary]] is sent | The alert is listed and marked as in maintenance. |
| Someone acknowledges or resolves an alert in maintenance | That works as always: a window does not change the state of an alert. |

When a silence and a window both cover an alert, the alert waits for whichever ends last. A group remembers every window that keeps one of its alerts quiet, so ending any of them early takes effect at once, and its timeline names each. An alert that a window covers gets that record even when the rest of its group is told about.

Beacon keeps nothing in the process for this. What a group or an escalation waits for is stored with it, so a restart or another replica carries on, and each alert pages once whatever the number of replicas.

## In the configuration files

```yaml
maintenance_windows:
  - name: database-patching
    reason: Weekly patching of the database servers
    match:
      service: postgres
    match_re:
      host: "db[0-9]+"
    starts_at: 2026-01-06T02:00:00+01:00
    duration: 2h
    repeat: weekly
    time_zone: Europe/Berlin
```

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Unique among the windows of the files |
| `reason` | yes | Why, at most 1000 characters |
| `match`, `match_re` | at least one | Labels with an exact value, and labels with a pattern, as in a routing rule |
| `starts_at` | yes | When the first occurrence begins, in RFC 3339 form |
| `ends_at` or `duration` | exactly one | When the first occurrence ends, or how long it lasts |
| `repeat` | no | `daily` or `weekly` |
| `repeat_until` | no | For a window that repeats: the last moment at which an occurrence may begin |
| `time_zone` | no | IANA zone; UTC when left out |

A reload applies a change at once: a window that is removed or no longer covers an alert lets it page, and one that is added covers alerts that are open. `beacon validate` checks the windows like the rest of the files.

The windows of the files are held by each replica in memory, from the files it loaded, and are not stored in the database. **Reload every replica after changing them**, as for any change to the files ([[configuration#Reload without a restart]]): until then a replica that still has the old files decides with the old windows.

## Who may do what

Every route needs a signed-in user or an API token; see [[access]]. **Members and admins alike may list, create and end windows**, including those that someone else created, as for silences. A window of the files cannot be ended through the API or the web interface. Creating and ending are logged with who did it.

## API

```
GET    /api/v1/maintenance-windows              the active and pending windows, of the files and of the API
GET    /api/v1/maintenance-windows?ended=true   those and the ended ones
POST   /api/v1/maintenance-windows              create one
GET    /api/v1/maintenance-windows/<id>         one window of the API
DELETE /api/v1/maintenance-windows/<id>         end one, with every occurrence it had to come
```

### Create

```sh
curl -X POST https://beacon.example.com/api/v1/maintenance-windows \
  -H "Authorization: Bearer $BEACON_TOKEN" \
  -d '{
    "matchers": [{"label": "service", "operator": "=", "value": "checkout"}],
    "starts_at": "2026-03-03T22:00:00Z",
    "duration": "2h",
    "repeat": "weekly",
    "time_zone": "Europe/Berlin",
    "reason": "weekly deploy of checkout"
  }'
```

| Field | Required | Meaning |
|---|---|---|
| `matchers` | yes | One to twenty of `{"label", "operator", "value"}`, as for a silence |
| `starts_at` | no | When the first occurrence begins. Now when left out. A window that happens once and begins in the past begins now; one that repeats may have begun in the past, and its first occurrence sets the time of day. At most a year ahead. |
| `ends_at` | one of | When the first occurrence ends |
| `duration` | one of | How long each occurrence lasts, such as `30m` or `2h`, counted from the start |
| `repeat` | no | `"daily"`, `"weekly"`, or `null` for a window that happens once |
| `repeat_until` | no | For a window that repeats: the last moment at which an occurrence may begin |
| `time_zone` | no | IANA zone; UTC when left out |
| `reason` | yes | Why, at most 1000 characters |

The answer is `201` with the window:

```json
{
  "id": "8d6e7c55-7f0b-4bd6-a1a4-5b1f2a9a0c21",
  "name": null,
  "provisioned": false,
  "matchers": [{"label": "service", "operator": "=", "value": "checkout"}],
  "starts_at": "2026-03-03T22:00:00Z",
  "ends_at": "2026-03-04T00:00:00Z",
  "repeat": "weekly",
  "repeat_until": null,
  "time_zone": "Europe/Berlin",
  "reason": "weekly deploy of checkout",
  "created_by": "ada@example.com",
  "created_by_token": null,
  "created_at": "2026-03-01T12:00:00Z",
  "ended_at": null,
  "state": "pending",
  "occurrence": {"starts_at": "2026-03-03T22:00:00Z", "ends_at": "2026-03-04T00:00:00Z"}
}
```

`occurrence` is the one in force, or the next one, and `null` for a window that has ended. A window of the files has `provisioned: true`, its `name`, and `null` for `id` and the author. The list is ordered by state, active first, then by the start of the next occurrence; it is paged with `limit` and `cursor` like every list ([[api]]).

### On an alert

Every alert of the API ([[api#An alert]]) has `maintenance`: the window that keeps it quiet now, the one that ends first when several do, or `null`.

```json
"maintenance": {"id": null, "name": "database-patching", "reason": "Weekly patching of the database servers", "ends_at": "2026-01-13T03:00:00Z"}
```

A resolved alert is never in maintenance. The preview of a silence (`POST /api/v1/silences/preview`) answers the same field, which is how the form for a new window shows what it would keep quiet.

## Metrics

`beacon_notifications_held_total{reason}` counts each time a group's notification or escalation began to wait for a silence or a maintenance window, once for each, with `reason` `silence` or `maintenance`. See [[metrics]].
