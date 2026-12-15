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

A replica sends a `GET` request every `interval` while it is healthy, which means both of these:

- **Postgres answers it.**
- **Its background work gets on.** That is delivering notifications, notifying about groups, running escalation steps, looking for missed heartbeats, ending snoozes and handing over schedules. None of them hangs, and none has failed for more than two minutes without completing anything.

A replica that is not healthy sends nothing, logs `not pinging the dead man's switch` with the reason, and starts again within seconds of recovering.

**Every replica pings for itself.** The switch stays quiet while at least one healthy replica is running, and no replica has to know about the others.

Any `2xx` answer is a success. Redirects are not followed. A ping that fails is tried again after 30 seconds, or after the interval if that is shorter.

### What it does not tell you

- **That messages arrive.** Beacon is healthy while Slack refuses its token. Watch deliveries with the rules in [[metrics#Alerting on Beacon itself]]. They need a Prometheus that works, with a route to people that does not go through Beacon.
- **That every alert gets through.** When one group always fails and others succeed, Beacon is healthy. The log has an error for each attempt, with the identifier of the group or of the notification, or the name of the heartbeat. Snoozes and schedule handoffs are different: one that always fails holds up those behind it, so the replica is then not healthy.
- **That the work it completed paged anyone.** A group that resolved before its first notification needs no page. It counts as completed work all the same, and clears the failures before it.
- **That one notification is lost, with several replicas.** Each replica counts only the failures it saw itself, and the replicas share the attempts of a delivery. A notification that keeps failing inside Beacon may therefore stop the pings late, or not at all. `BeaconNotificationsGivenUp` ([[metrics#Alerting on Beacon itself]]) reports the loss, if your Prometheus works.
- **That alerts come in.** A Prometheus that has stopped sends nothing, and Beacon is healthy. Watch it with a heartbeat ([[heartbeats]]).
- **That one replica of several is broken**, as long as another is healthy.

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
