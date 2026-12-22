---
title: Dead man's switch
tags: [operations, monitoring]
date: 2026-12-15
---

When Beacon is down, Beacon cannot tell you. So it can ping an outside service, a dead man's switch, for as long as it is healthy. When the pings stop, that service tells someone.

```yaml
dead_mans_switch:
  url: {env: BEACON_DEAD_MANS_SWITCH_URL}
  interval: 1m
```

| Field | Meaning |
|---|---|
| `url` | The address to request, an `http` or `https` URL. It is a secret, given as a reference ([[configuration#Secrets]]), because whoever has it can keep the switch quiet while Beacon is down. |
| `interval` | How often each healthy replica requests it, at least `10s` |

Without the block nothing is sent. It is in one file at most, and a reload applies it at once.

> [!warning] The switch must not depend on what it watches
> Have it notify people directly, by email, SMS or its own app, and never through Beacon. If you host it yourself, run it on another machine than Beacon and its Postgres, and better in another network.

## When Beacon pings

A replica sends a `GET` request every `interval` while it is healthy, and while every other replica is too. Healthy means both of these:

- **Postgres answers it.**
- **Its background work gets on.** That is delivering notifications, notifying about groups, running escalation steps, looking for missed heartbeats, ending snoozes and handing over schedules. None of them hangs, and none has failed for more than two minutes without completing anything.

A replica that is not healthy sends nothing, logs `not pinging the dead man's switch` with the reason, and starts again within seconds of recovering.

### With several replicas

**Every replica pings for itself, and only while all of them are healthy.** Each replica says in Postgres every ten seconds whether it is healthy. When one is not, the others stop pinging too, and log `not pinging the dead man's switch: another replica is not healthy` with its name and its reason. So the switch goes quiet when any one replica cannot deliver, not only when all of them cannot, and the pings start again within seconds of its recovery.

- **A replica that stops cleanly**, as in a rollout or a scale-down, says so on its way out, and holds back nobody.
- **A replica that is starting** tells the others nothing until it is healthy, or until 30 seconds have passed, so a rollout does not silence the switch while new replicas wait for their workers' first pass.
- **A replica that has said nothing for a minute** no longer counts, even if it said last that it was unhealthy: it was killed, its machine is gone, or it cannot reach Postgres. Such a replica gets no traffic and claims no work, so it loses no alert, and the others go on pinging. They log `replicas have not said for a minute whether they are healthy, and are taken to have stopped` with its name, and its record is removed after three minutes. A replica that is up and cannot reach Postgres fails its readiness probe, and the replicas that can reach it still page.
- **A replica is known by its host name, the address it listens on and a random part** that it keeps until the process ends, because replicas can share a host name (Compose's `hostname` with several replicas). The log names it that way. A process that crashes and restarts in the same container therefore comes back under a new name, and its old row stays until it is stale or removed: an unhealthy one holds back the pings for at most a minute, and a crash loop leaves one row per restart for three minutes.

The pings of all healthy replicas count as one: the outside service hears from whichever pings first.

Any `2xx` answer is a success. Redirects are not followed. A ping that fails is tried again after 30 seconds, or after the interval if that is shorter.

### What it does not tell you

- **That messages arrive.** Beacon is healthy while Slack refuses its token. Watch deliveries with the rules in [[metrics#Alerting on Beacon itself]]. They need a Prometheus that works, with a route to people that does not go through Beacon.
- **That every alert gets through.** When one group always fails and others succeed, Beacon is healthy. The log has an error for each attempt, with the identifier of the group or of the notification, or the name of the heartbeat. Snoozes and schedule handoffs are different: one that always fails holds up those behind it, so the replica is then not healthy.
- **That the work it completed paged anyone.** A group that resolved before its first notification needs no page. It counts as completed work all the same, and clears the failures before it.
- **That one notification is lost, with several replicas.** Each replica counts only the failures it saw itself, and the replicas share the attempts of a delivery. A notification that keeps failing inside Beacon may therefore stop the pings late, or not at all. `BeaconNotificationsGivenUp` ([[metrics#Alerting on Beacon itself]]) reports the loss, if your Prometheus works. A replica whose deliveries all keep failing does stop every replica's pings.
- **That alerts come in.** A Prometheus that has stopped sends nothing, and Beacon is healthy. Watch it with a heartbeat ([[heartbeats]]).

## Healthchecks.io

[Healthchecks.io](https://healthchecks.io/) is a hosted service that is also open source.

1. Add a check with the schedule type **Simple**, a **period** of 1 minute and a **grace time** of 5 minutes.
2. Under the check's notification methods, choose how it reaches you. Not through Beacon.
3. Copy the ping URL, which looks like `https://hc-ping.com/<uuid>`, and give it to Beacon as `BEACON_DEAD_MANS_SWITCH_URL`.

It asks for no more than five pings a minute for one check. With an interval of `1m` that allows five replicas; with more, use a longer interval and a longer period.

## Self-hosted: Uptime Kuma

[Uptime Kuma](https://github.com/louislam/uptime-kuma) does the same with a monitor of the type **Push**.

1. Add a monitor of the type **Push** with a **heartbeat interval** of 60 seconds and a few **retries**, so that one late ping pages nobody.
2. Choose its notifications. Not Beacon.
3. Copy the push URL, which looks like `https://kuma.example.com/api/push/<token>?status=up&msg=OK&ping=`, and give it to Beacon as it is.

Healthchecks can be [hosted by yourself](https://healthchecks.io/docs/self_hosted/) too, and is then set up as above with the address of your own instance.

Any other service works that takes a `GET` request at a fixed address and complains when none arrives.

## Choose the times

The time until someone hears of it is the period plus the grace of the service. Make it longer than an upgrade of Beacon takes, during which a single replica sends nothing, and than a failover of your Postgres. Five minutes suits most installs.

## Try it

1. Start Beacon with the block, and see the first ping arrive at the service within about ten seconds.
2. Stop Beacon, or its Postgres, and wait until the service tells you. This is the only proof that the whole path works, so do it once for each change to it.

## Metrics

`beacon_dead_mans_switch_pings_total` counts the pings by `result`, `success` or `failure`. The rule `BeaconDeadMansSwitchFailing` fires when pings fail and none gets through ([[metrics]]).
