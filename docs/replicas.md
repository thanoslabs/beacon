---
title: Several replicas
tags: [deployment, operations]
date: 2026-12-21
---

Beacon can run as several replicas on one Postgres, so that one process, one machine or one rollout does not stop the pages. Every replica serves every route and runs every background worker. What one replica does is claimed in Postgres, so each alert is paged once, each timer fires once, and a replica that stops takes nothing with it.

## What the replicas share

- **Postgres, and nothing else.** Everything that must survive a restart or be seen by another replica is a row: alerts, timers, sessions, claims, schedules, health. There is no leader, no cache to warm and no traffic between replicas.
- **The same configuration files and secrets.** Each replica reads its own copy of the files (`--config`) and its own environment. Keep them equal: mount the same files and the same secrets into every replica. While they differ, as during a rollout, see [Rollouts](#rollouts).
- **One address in front of them.** A load balancer may send any request to any replica, without sticky sessions: a session is a row, and a button press from Slack or Discord can arrive anywhere. Give Slack, Discord, your alert sources and the identity provider that one address, and set `auth.public_url` to it.

### Connections

Each replica keeps a pool of connections (`--database-max-conns`, `BEACON_DATABASE_MAX_CONNS`; by default the larger of 4 and the number of CPUs). While it applies the configuration, at start and on a reload, it opens one more, which holds the lock that makes replicas apply one at a time ([[configuration#Replicas with different files during a rollout]]). Let Postgres accept at least the number of replicas times one more than the pool, with room for a rollout, when old and new replicas run together.

A connection pooler such as PgBouncer must run in **session mode** for Beacon: migrations and the configuration take advisory locks, which belong to a session.

## Health checks

| Probe | Route | Answers `200` when |
|---|---|---|
| Liveness | `GET /healthz` | the process runs |
| Readiness | `GET /readyz` | Postgres answers and the replica is not shutting down |

A replica that starts applies pending migrations and then the configuration, before it listens. Both wait for other replicas that do the same: migrations under an advisory lock, the configuration for up to two minutes. Give the start that long, for instance with a `startupProbe` on `/healthz` that allows two and a half minutes, so that an orchestrator does not kill a replica that waits its turn.

A replica that receives `SIGTERM` stops taking requests, lets the background work in progress finish, and removes its record from the [[dead-mans-switch]], within `--shutdown-timeout` (30 seconds by default). Give the orchestrator's grace period a little more.

## Rollouts

A rolling update is safe: replace replicas one at a time, and wait for each to be ready.

- **A new release** applies its migrations when its first replica starts, under an advisory lock, so they run once. Upgrade one release at a time, and read the release notes for a migration that an older replica cannot run beside.
- **A change of the files** reaches each replica when it restarts or is sent `SIGHUP`. What Postgres holds is the configuration that a replica applied last, so while old and new files run side by side the last one to apply wins. A heartbeat is always judged by the configuration applied last, whichever replica takes its check-in ([[heartbeats]]). An escalation that is in progress follows the policy of the replica that runs its next step. Once every replica has the new files, reload or restart one of them if an old one applied its files last ([[configuration#Replicas with different files during a rollout]]).
- **A replica that is killed** instead of stopped leaves its claims. A notification it was sending is sent by another replica once its claim runs out, within about a minute; a timer it had not reached is still due, and another replica fires it.

## What to watch

- **The dead man's switch** pings only while every replica that reports is healthy, so one replica that cannot deliver silences it ([[dead-mans-switch#With several replicas]]). A replica that has stopped reporting for a minute no longer counts.
- **Facts about the whole install**, such as the depth of the queue or who is on call, are read from Postgres by every replica alike. Read them with `max`, never `sum`; the example rules and the dashboard do ([[metrics]]).
- **Counters are per replica.** Sum them over the replicas for the install: pages, notification attempts, alerts opened.
- **The log.** `another replica is not healthy` names the replica that holds back the dead man's switch and why. `check-in ignored` that goes on after a rollout means that replicas still run different files.

## How this is tested

`TestSeveralReplicas` in `internal/e2e` runs three replicas of the real binary on one Postgres with one fake Slack, and uses them from outside: an alert is paged once and escalated once whichever replica runs the steps; an acknowledgement at one replica stops the escalation and the re-page a minute later happens once; a snooze set at a replica that is then killed ends once and pages again; a heartbeat that checked in at a replica that is then killed is missed once by another; an alert taken by a replica that stops at once is paged by the others; and a rolling change of the files moves the pages to the new channel, also for the re-page of an escalation that began before it. CI runs it with the other end-to-end tests.
