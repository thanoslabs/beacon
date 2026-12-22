---
title: Alert summaries
tags: [notifications, configuration]
date: 2026-12-17
---

An alert that stays open for weeks stops being news, and then nobody looks at it. A summary brings it back: at a fixed time, Beacon posts how many alerts fired and were resolved, and lists those that are still open, the oldest first.

```yaml
# Every alert, on Mondays at 09:00 UTC.
summary:
  integration: slack
  channel: "#operations"

escalation_policies:
  - name: platform-default
    # The alerts of this policy, every morning.
    summary:
      integration: slack
      channel: "#platform-alerts"
      period: 1d
      time: "08:30"
      time_zone: America/Toronto
    steps: [...]
```

A `summary` at the top level is about the whole instance, and is in one file at most. A `summary` of an escalation policy is about the alerts of that policy ([[configuration#How an alert is routed]]). Have either, both or neither: nothing is sent unless a file asks for it.

| Field | Required | Meaning |
|---|---|---|
| `integration` | yes | A Slack, Discord or email integration. An outbound webhook cannot carry a summary. |
| `channel` | yes | Where it is sent: a Slack channel, a Discord channel by its numeric ID, or an email address |
| `period` | no | How often, and how much time it covers: a whole number of days or weeks, at most `52w`. `1w` when it is left out. |
| `day` | no | The weekday, for a period of whole weeks. `monday` when it is left out. |
| `time` | no | The time of day. `"09:00"` when it is left out. |
| `time_zone` | no | The zone of `day` and `time`, such as `Europe/London`. `UTC` when it is left out. |

> [!note] Upgrading
> Add `summary` once every replica runs a release that has it. An older one refuses a file with a setting it does not know.

## What it says

```
Alert summary for the escalation policy platform-default
Mon 7 Dec 09:00 to Mon 14 Dec 2026 09:00 UTC
12 fired, 10 resolved, 3 still firing (1 acknowledged)

Still firing, oldest first
🔴 Certificate expires soon  alertname=CertExpiry host=web2 · warning, for 19 days
🟡 Disk is full on db1  alertname=DiskFull host=db1 · critical, for 6 days, acknowledged · 📝 Ada Lovelace: waiting for the new disk
🔴 Backup is late  alertname=BackupLate job=nightly · warning, for 3 hours, silenced
```

- **Fired** and **resolved** count what happened in the period. An alert that did both counts in both. Repeated deliveries of an open alert do not count.
- **Still firing** is every alert that is not resolved when the summary is sent, however long ago it began. An alert that someone acknowledged or snoozed is included and says so: its source still reports it, and it is the easiest one to forget.
- **The newest [[notes|note]]** on a listed alert, or on its group, follows it, clipped to a few words: who wrote it and the start of what they wrote.
- **A silenced alert is listed too**, and marked. A silence stops notifications about an alert ([[silences]]); the alert is still open. So is an alert that a maintenance window keeps quiet, marked `in maintenance` ([[maintenance-windows]]), and an alert that a broader one inhibits, marked `inhibited` ([[inhibition]]).
- Twenty alerts are listed, and the rest are counted. With `auth.public_url` set, a link leads to the list in the web interface.

A quiet period gets a summary as well. "0 fired" is an answer, and no message could also mean that something is broken.

A summary pages nobody. It mentions no one, has no buttons and is never edited.

## When it is sent

- **The first summary** comes at the next moment that the settings name, and covers the whole period before that, also the part before you added it.
- The time on the clock stays the same when daylight saving begins or ends.
- **It is sent a minute after its period ends**, so that an alert which Beacon was still storing at that moment is counted.
- **Each summary begins where the last one that was delivered ended.** When Beacon was down at the time, it sends one summary when it is back, about everything since. An alert that took longer than that minute to store, or that was stored by a replica whose clock is more than a minute behind, can be missing from the counts of both summaries. An alert that is still open is always listed.
- **A delivery that fails is tried again**, eight times over about four hours. Then it is logged as an error, and the next summary covers its period too. A failure that a retry cannot fix, such as a channel that does not exist, is given up at once.
- With several replicas, one of them sends it. If a replica dies at the moment of sending, another sends it a minute later; should the first message have arrived after all, you see it twice.
- **A change of `period`, `day`, `time` or `time_zone`** applies to the next summary, which still begins where the last one ended. A period that has ended when you reload and was not delivered yet, because its summary is being sent or tried again, stays as it is and is sent; the new settings say when the one after it ends. A change of channel or integration applies at once, and a summary that was given up is then sent again at once: correct the channel, reload, and it arrives. That also holds when you correct it while Beacon is still trying the wrong one. After a summary that was delivered, such a change sends nothing extra.
- A summary that is removed from the files stops. If it returns, it starts afresh.

The attempts are counted in `beacon_notification_attempts_total` and `beacon_notifications_failed_total` like those of other messages ([[metrics]]), so the rules that watch deliveries watch summaries too.
