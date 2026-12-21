---
title: Heartbeats
tags: [sources, heartbeats, ingestion]
date: 2026-12-15
---

A heartbeat pages when something that should check in regularly stops doing so: a cron job that no longer runs, a backup that hangs, a Prometheus that is down and so cannot say that anything is wrong.

It is a source of the type `heartbeat`. Whatever posts to its endpoint checks in, and when nothing has for the interval and the grace, Beacon opens an alert. The next check-in resolves it.

```yaml
sources:
  - name: nightly-backup
    type: heartbeat
    token: {env: BEACON_HEARTBEAT_BACKUP_TOKEN}
    heartbeat:
      interval: 1d
      grace: 2h
    labels:
      team: dba
      service: postgres
      severity: critical
```

| Field | Meaning |
|---|---|
| `heartbeat.interval` | How often a check-in is expected, at least `10s` |
| `heartbeat.grace` | How much later than that it may come. Required: a job that runs daily never takes exactly as long as yesterday. |
| `labels` | What the alert carries. Routing, severity, silences and the service read them as they read the labels of any alert ([[configuration#How an alert is routed]]). |

The other fields of a source apply as usual ([[configuration#Sources]]). `beacon validate` checks all of it, including that `severity` is a level Beacon knows.

## Check in

```sh
curl --fail --silent --show-error -X POST \
  --connect-timeout 10 --retry 30 --retry-delay 10 --retry-connrefused \
  -H "Authorization: Bearer $BEACON_HEARTBEAT_BACKUP_TOKEN" \
  https://beacon.example.com/api/v1/ingest/nightly-backup
```

The retries last five minutes, which is longer than a restart of Beacon takes. A job that runs once a day has one check-in to lose, and without `--retry-connrefused` curl gives up at once when Beacon is not listening.

Check in when the work has succeeded, so that a job that fails is missed as one that never ran: `backup.sh && curl ...`.

The endpoint and the token work like those of every source. The body may be anything, or nothing, up to 4 MiB. Checking in twice is harmless.

| Status | `result` | Meaning |
|---|---|---|
| `200` | `checked_in` | The check-in was recorded |
| `200` | `resolved` | It was recorded, and it resolved the alert in `alert_id` |
| `200` | `ignored` | The body is a notification with `"status": "resolved"`, which is not a check-in; see below |
| `401` | | The source does not exist or the token is wrong |
| `413` | | The body is larger than 4 MiB |
| `500` | | Beacon could not store the check-in. Send it again. |

## When it is missed

- **A heartbeat that has never checked in is not missed.** Watching starts with the first check-in, so a source can be configured before the job that uses it is deployed. It also means that a job that was never set up right is never reported: check in once by hand, or look for `heartbeat checked in` in Beacon's log.
- **One alert for one miss.** It opens once, at the moment the grace ends, and pages through its escalation policy like any alert. It can be acknowledged, snoozed, silenced and resolved like one. Resolved by hand while nothing checks in, it stays resolved: the heartbeat is watched again from its next check-in.
- **The alert is called after the source.** It has the labels `alertname` and `heartbeat`, both the name of the source, unless `labels` sets them. With the default grouping each heartbeat is therefore a group of its own. If your `group_by` leaves `alertname` out, add `heartbeat`, or one missed heartbeat that someone has acknowledged hides the next.
- **After an outage, a heartbeat gets a full interval and grace.** A check-in that was sent while Beacon was down did not arrive. Every replica looks for missed heartbeats once a second and writes down that it did, by Postgres's clock, so replicas whose clocks disagree agree on it. When one finds that nobody has looked for more than 15 seconds, Beacon was down or could not reach Postgres, and every heartbeat whose check-in was expected by then gets its interval and grace again from that moment. One that was not expected yet keeps its timer. Such a lapse is logged (`no replica looked for missed heartbeats for a while`) and counted in `beacon_heartbeat_watch_lapses_total`. While one replica of several keeps looking, restarting the others delays nothing; a single replica that is down for longer than 15 seconds counts as an outage. Let the sender retry anyway, so that a short restart costs no check-in.
- **A reload applies at once.** A heartbeat that waits for its next check-in is measured by the new interval and grace, from its last check-in, or from the end of an outage that gave it its time again. A source that leaves the files is no longer watched: its open alert, if it has one, stays open until someone resolves it. If the source returns it waits for its first check-in again, and that check-in resolves the alert if it is still open.
- **During a rollout, the files applied last decide.** The interval and grace are stored in Postgres when the files are applied, and every check-in is measured by those, whichever replica takes it. So while old and new replicas run side by side, a heartbeat whose interval the rollout changed is judged by the new one. A heartbeat that the rollout removed is not watched: an old replica answers its check-ins with `"result": "ignored"` and `"reason": "not a heartbeat in the configuration applied last"`, logs `check-in ignored`, and records nothing, so if the source returns later it waits for its first check-in again. If those warnings go on after a rollout has finished, replicas still run different files, or an old replica applied its files last. Reload or restart one replica with the new files, so that they are applied last (issue 164 is about refusing the older files). A heartbeat that the rollout adds is watched by the new replicas; the old ones refuse its check-ins until they are replaced.

The state is a row in Postgres, so it survives a restart. Every replica looks for missed heartbeats once a second, and the one that finds one holds its row, opens the alert and stops the timer in one transaction, so a miss opens one alert however many replicas run.

## On the timeline

| Event | Written when |
|---|---|
| `heartbeat_missed` | The alert was opened. The event holds the `last_check_in_at`, when the next one was `due_at`, the `interval` and the `grace`. |
| `heartbeat_recovered` | Something checked in again. The event holds the `last_check_in_at` before it. It is written also when a person had resolved the alert already. |

They come beside `fired` and `resolved` ([[alert-lifecycle]]).

## Watch a Prometheus and its Alertmanager

An alert that always fires proves that Prometheus evaluates rules and that Alertmanager delivers. kube-prometheus ships one, called `Watchdog`; without it, add the rule:

```yaml
- alert: Watchdog
  expr: vector(1)
  labels: {severity: none}
```

Give it a heartbeat source in Beacon:

```yaml
sources:
  - name: prod-prometheus
    type: heartbeat
    token: {env: BEACON_HEARTBEAT_PROMETHEUS_TOKEN}
    heartbeat:
      interval: 2m
      grace: 3m
    labels: {team: platform, severity: critical}
```

And send the alert there from Alertmanager, often, and nowhere else:

```yaml
route:
  routes:
    - matchers: [alertname = "Watchdog"]
      receiver: beacon-heartbeat
      group_wait: 0s
      group_interval: 1m
      repeat_interval: 1m
receivers:
  - name: beacon-heartbeat
    webhook_configs:
      - url: https://beacon.example.com/api/v1/ingest/prod-prometheus
        send_resolved: false
        http_config:
          authorization:
            credentials_file: /etc/alertmanager/beacon-heartbeat-token
```

- **The interval must allow for both of Alertmanager's.** It looks at a group every `group_interval` and repeats it when `repeat_interval` has passed, so two notifications can be as far apart as the sum of the two. Make `heartbeat.interval` at least that sum.
- **A Prometheus that stops is noticed later than an Alertmanager that does.** Prometheus gives each alert an end time some minutes ahead, and Alertmanager goes on repeating `Watchdog` until then. With the times above, and rules evaluated every 30 seconds, a stopped Alertmanager was missed 5 minutes after its last check-in, and a stopped Prometheus 7 minutes and 41 seconds after it stopped (measured with Prometheus 3.16.0 and Alertmanager 0.35.0).
- **`send_resolved: false`**, because the end of `Watchdog` is the opposite of a check-in. Beacon ignores a notification that says `resolved` in any case.
- Put this route before the one that sends everything to Beacon ([[alertmanager]]).

To watch the rest of the way, from Beacon to the people, see [[metrics#Alerting on Beacon itself]]. To hear of it when Beacon itself is down, see [[dead-mans-switch]].

## Metrics

`beacon_heartbeat_check_ins_total` counts the requests to each heartbeat source, and `beacon_heartbeats_missed_total` the misses ([[metrics]]). They are apart from the metrics of the other sources, so that a heartbeat that rightly checks in once a day is not reported as a source gone silent.
