---
title: Several replicas
tags: [deployment, operations]
date: 2026-12-21
---

Beacon can run as several replicas on one Postgres, so that one process, one machine or one rollout does not stop the pages. Every replica serves every route and runs every background worker. What one replica does is claimed in Postgres, so each alert is paged once, each timer fires once, and a replica that stops takes nothing with it. Delivery is at least once, as with one replica: a replica that dies after Slack accepted a message but before it recorded that causes the message to be sent again ([[notifications]]).

## What the replicas share

- **Postgres, and nothing else.** Everything that must survive a restart or be seen by another replica is a row: alerts, timers, sessions, claims, schedules, health. There is no leader, no cache to warm and no traffic between replicas.
- **The same configuration files and secrets.** Each replica reads its own copy of the files (`--config`) and its own environment. Keep them equal: mount the same files and the same secrets into every replica. While they differ, as during a rollout, see [Rollouts](#rollouts).
- **One address in front of them.** A load balancer may send any request to any replica, without sticky sessions: a session is a row, and a button press from Slack or Discord can arrive anywhere. Give Slack, Discord, your alert sources and the identity provider that one address, and set `auth.public_url` to it.

### Connections

Each replica keeps a pool of connections (`--database-max-conns`, `BEACON_DATABASE_MAX_CONNS`; without either, and without `pool_max_conns` in the database URL, the larger of 4 and the number of CPUs). While it applies the configuration, at start and on a reload, it opens one more, which holds the lock that makes replicas apply one at a time ([[configuration#Replicas with different files during a rollout]]). Let Postgres accept at least the number of replicas times one more than the pool, with room for a rollout, when old and new replicas run together.

A connection pooler such as PgBouncer must run in **session mode** for Beacon: migrations and the configuration take advisory locks, which belong to a session. Through a proxy (Cloud SQL Auth Proxy, RDS Proxy, PgBouncer), Postgres sees the proxy's connection, so the lock of a replica that died while it applied its files is let go only when the proxy notices that the replica is gone, not within the minute it takes with a direct connection.

## Health checks

| Probe | Route | Answers `200` when |
|---|---|---|
| Liveness | `GET /healthz` | the process runs |
| Readiness | `GET /readyz` | Postgres answers and the replica is not shutting down |

A replica that starts applies pending migrations and then the configuration, before it listens. Both wait for other replicas that do the same. Migrations wait under an advisory lock with no time limit, as long as the replica that applies them takes. The configuration waits for up to two minutes, and the start fails after that. A `startupProbe` on `/healthz` that allows two and a half minutes leaves room for the wait on the configuration, so that an orchestrator does not kill a replica that waits its turn; it does not leave room for a slow migration, so give a release whose notes announce one more time, or run `beacon migrate` before the rollout.

A replica that receives `SIGTERM` stops taking requests, lets the background work in progress finish, and removes its record from the [[dead-mans-switch]], within `--shutdown-timeout` (30 seconds by default). Give the orchestrator's grace period a little more.

## Rollouts

A rolling update is safe: replace replicas one at a time, and wait for each to be ready.

- **A new release** applies its migrations when its first replica starts, under an advisory lock, so they run once. Upgrade one release at a time, and read the release notes for a migration that an older replica cannot run beside.
- **A change of the files** reaches each replica when it restarts or is sent `SIGHUP`. What Postgres holds is the configuration that a replica applied last, so while old and new files run side by side the last one to apply wins. A heartbeat is always judged by the configuration applied last, whichever replica takes its check-in ([[heartbeats]]). An escalation that is in progress follows the policy of the replica that runs its next step. An old replica can apply its files after a new one, as when it restarts during the rollout; once every replica has the new files, reload or restart one of them so that the new files are applied last ([[configuration#Replicas with different files during a rollout]]). Issue 164 is about refusing the older files instead.
- **A replica that is killed** instead of stopped leaves its claims. A notification it was sending is sent by another replica once its claim runs out, about 45 seconds later; a timer it had not reached is still due, and another replica fires it.

## What to watch

- **The dead man's switch** pings only while every replica that reports is healthy, so one replica that cannot deliver silences it ([[dead-mans-switch#With several replicas]]). A replica that has stopped reporting for a minute no longer counts.
- **Facts about the whole install**, such as the depth of the queue or who is on call, are read from Postgres by every replica alike. Read them with `max`, never `sum`; the example rules and the dashboard do ([[metrics]]).
- **Counters are per replica.** Sum them over the replicas for the install: pages, notification attempts, alerts opened.
- **Heartbeat watch lapses.** `beacon_heartbeat_watch_lapses_total` counts the times a replica found that no replica had looked for missed heartbeats for 15 seconds, and gave the heartbeats that were due their interval and grace again ([[heartbeats]]). With several replicas it should stay at zero through restarts and rollouts; it moves when every replica was down or none could reach Postgres. Sum it over the replicas.
- **The log.** `another replica is not healthy` names the replica that holds back the dead man's switch and why. `check-in ignored` that goes on after a rollout means that replicas still run different files, or that an old replica applied its files last; reload or restart a replica with the new files.

## How this is tested

`TestSeveralReplicas` in `internal/e2e` runs three replicas of the real binary on one Postgres with one fake Slack, and uses them from outside:

- an alert is paged once and escalated once, whichever replica runs the steps;
- a snooze stored by a replica that is then killed ends once, and the others page again; a heartbeat whose check-in a replica stored before it was killed is missed once by another. These show that what a replica stored is acted on by the others;
- an alert at a replica that stops at once is paged, by it before it stops or by another;
- a replica is killed while Slack holds its request, and another replica sends the page, once, when the claim runs out;
- a rolling change of the files, one `SIGHUP` at a time, moves the pages to the new channel, also for the re-page of an escalation that began before it; and that re-page, a minute after an acknowledgement, happens once.

CI runs it with the other end-to-end tests. It does not exercise the usual Kubernetes rollout, where replicas restart with the new files rather than reload them, nor an old replica that applies its files last (issue 164).
