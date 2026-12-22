---
title: Escalation
tags: [escalation, on-call, notifications]
date: 2026-11-18
---

An escalation policy says who is told about an alert, in which order, and how long each of them has to respond before the next is told. Policies are defined in the configuration files ([[configuration#Escalation policies]]), and routing gives every alert group one ([[configuration#How an alert is routed]]).

```yaml
escalation_policies:
  - name: platform-default
    repeat: 2
    steps:
      - notify:
          - schedule: platform-primary
        timeout: 5m
      - notify:
          - team: platform
          - channel: "#platform-alerts"
            integration: slack
        timeout: 10m
      - notify:
          - user: ada@example.com
        timeout: 15m
```

[`examples/on-call`](https://github.com/thanoslabs/beacon/tree/main/examples/on-call) is a complete configuration with a rotation and a policy like this one.

With this policy the person on call for `platform-primary` is paged first. If five minutes pass and an alert of the group is still firing, the whole team and the channel are told. Ten minutes later Ada is. Fifteen minutes after that the policy starts again from its first step, and it does so twice (`repeat: 2`) before it gives up.

## How a group is escalated

| When | What happens |
|---|---|
| The group's first notification is due ([[notifications#Groups]]) | The first step runs: its targets are notified |
| A step's `timeout` has passed and an alert of the group is still firing | The next step runs. After the last step, the first runs again, `repeat` more times in all. |
| No alert of the group is firing any more | Escalation stops, at that moment. Nobody else is told. |
| A new alert joins a group whose escalation had stopped | Nobody is paged. The messages that exist are updated. |
| A snooze runs out in a group whose escalation had stopped | Escalation starts again from the first step |
| Every step has run, `repeat` + 1 times, and an alert is still firing | Escalation ends, and the alert stays firing. The timeline gets an `escalation_exhausted` event, and the log a warning. |
| The policy has `repage_after`, that much time has passed since escalation stopped, and the group is still not resolved | The group is paged again: see [[#Paging again]] |

- **Escalation is about the group**, like every notification. A group of fifty alerts is escalated once.
- **"Still firing" means firing.** An alert that has been acknowledged or snoozed has been taken by someone, and a resolved one is over. Escalation goes on as long as at least one alert of the group is `firing`: acknowledging one alert of two does not stop it, acknowledging the group does.
- **Acknowledging, snoozing and resolving stop it**, whoever does it and from wherever: a person in Slack, the source that resolves the alert. The escalation's timer is cleared in the same database transaction as the change.
- **One page per alert group.** Once a group has been taken, which is when none of its alerts is firing any more, it never pages again because of new alerts. An alert that joins it later is firing, and every message about the group is edited to show it, but an edit notifies nobody and no step runs. The same holds for a group whose policy ran out. Whoever acknowledged the group has taken the problem, and more alerts of the same group are more of that problem; alerts that are a different problem belong in a different group, which `group_by` decides ([[configuration#Grouping]]). A policy can opt in to [[#Paging again|paging again]] after a stated time.
- **A snooze that runs out starts the policy again**, from its first step, straight away. Without `repage_after`, that is the one way an alert group pages a second time: whoever snoozed it asked to be reminded.
- **A step that reaches a destination a second time says the alert again.** In Slack that is a new message, because editing the one that is there notifies nobody; the old message is turned into a pointer to the new one. See [[slack#The message]].

## Paging again

By default a group that has been acknowledged is never paged again, and a policy that ran out leaves its alerts firing in silence. A policy can ask for more:

```yaml
escalation_policies:
  - name: platform-default
    repage_after: 4h
    steps:
      - notify:
          - schedule: platform-primary
        timeout: 5m
```

With `repage_after`, a group that is still not resolved four hours after its escalation stopped is paged again, and again four hours after that, until it is resolved.

- **The interval counts from when someone took the group**: the moment its last firing alert was acknowledged or snoozed. Acknowledging further alerts of the group later does not push it back. When nobody responds it counts from the moment the policy ran out, and whoever acknowledges after that gets the whole interval from then.
- **An acknowledged group gets the first step**, and no more: someone has it, and this is a reminder. It stays acknowledged. The first step resolves its targets anew, so after a handoff it reaches whoever is on call by then, which may not be the person who acknowledged.
- **A group with an alert that is firing gets the whole policy again**, step by step, until someone responds: one whose policy ran out, or one that an alert joined after it was acknowledged.
- **A snooze is left alone.** While everything that is open in the group is snoozed, a re-page that falls due pages nobody and waits another interval. The end of the snooze starts the policy again anyway.
- **A silence is left alone.** While every alert that the re-page would be about is silenced or in maintenance it waits for that to end, like a step does.
- `repeat` is something else: it runs the steps again straight away while nobody has responded. `repage_after` is for a group that was taken, or given up on, and is still open much later.

The timeline gets a `repaged` event, followed by the `escalated` event of the step. A reload applies here too: the setting is read when the timer runs out, so removing it stops re-pages that were already waiting. Adding or changing it applies from the next time an escalation stops.

> [!warning] Upgrade every replica first
> A replica of a release before `repage_after` clears the timer when it handles an acknowledgement, and the group is then not paged again. Add the setting once every replica runs a release that has it.

## Targets

| Target | Who is notified |
|---|---|
| `{schedule: <name>}` | Whoever is on call for the schedule at that moment, taking overrides into account ([[schedules#Who is on call]]) |
| `{team: <name>}` | Every member of the team: the ones listed in the files and the ones who belong through an identity provider group ([[access]]) |
| `{user: <email>}` | The user with that email address |
| `{channel: <channel>, integration: <name>}` | A shared destination: a Slack channel, a Discord channel by its numeric ID, or an email address |
| `{integration: <name>}` | An outbound webhook: one request to its address ([[outbound-webhook]]) |

People are resolved when the step runs, not when the alert arrives: a step that runs after a handoff pages the person who is on call by then.

### How a person is reached

A person is notified through an integration that can reach them directly: **a direct message in Slack or in Discord, and email**. Slack reaches the account that Beacon has linked to the user by their email address ([[slack#People]]), Discord the account that the person has linked themselves ([[discord#People]]), and email the address the person has in Beacon, which needs no linking ([[email#People]]).

- Without `via`, a person is reached through every Slack, Discord and email integration in the configuration.
- `via: [<integration>, ...]` on a schedule, team or user target narrows that to the integrations it names.
- In chat, the message is the group's message, with the same buttons as in a channel, and it is updated in place like one. By email, every change is a further message.

### Who is skipped

A target that cannot be notified is skipped. The step goes on with the others, each skipped target is logged as a warning, `escalation target not notified`, and the step's event on the timeline lists it with the reason:

| Reason | Meaning |
|---|---|
| `the person has no linked account for this integration` | Beacon found no Slack account with the user's email address, or the person has not linked their Discord account. See [[slack#People]] and [[discord#People]]; the metric `beacon_users_without_identity` counts such users. |
| `the schedule has nobody on call: a gap in coverage` | No member of the rotation is a user, and no override is in force. A gap is a legitimate state: it is logged as a warning, like every skip, and never as an error. |
| `the team has no members who are users` | |
| `no user has this email address` | The person has never signed in |
| `no integration in the configuration can reach a person directly` | There is no Slack, Discord or email integration |

**A person who has no linked account stays visible.** They are skipped for delivery, because there is nowhere to deliver to, but they were meant to be paged, and Beacon says so wherever it names who was paged: by their name followed by the service they are not connected to, as in `Grace Hopper (Slack not connected)`. The step's event holds that text as `shown_as`, with `not_connected`, and the group's messages in Slack and in Discord list the person that way next to the people they mention ([[slack#The message]], [[discord#The message]]).

A step in which everyone was skipped still counts: its timeout runs, and the next step follows. `beacon serve` logs a warning at start and at every reload for a policy none of whose targets can be reached at all.

## Silences

A silence keeps Beacon from telling people about an alert, and that includes telling more people ([[silences]]). When a step is due and every firing alert of the group is silenced, the step waits: it runs when the silence that ends first ends, or at once when that silence is expired. The timeline gets a `notification_silenced` event. A group with one alert silenced and another not goes on escalating.

A maintenance window does the same ([[maintenance-windows]]): when every firing alert of the group is silenced or in maintenance, the step waits until the earliest moment at which one of them is neither, and runs at once when a window it waits for is ended. The timeline gets a `notification_in_maintenance` event. A re-page waits in the same way.

So does an inhibition ([[inhibition]]): while every firing alert of the group is held back by a broader open alert, the step waits, and runs within a second of that alert resolving. The timeline gets a `notification_inhibited` event.

## Timers

The position of a group in its policy is a row in the database: the policy, the step that ran last, the pass, and when the next step is due.

- **One timer.** The next step and the next re-page are the same column, because a group waits for one or the other and never for both.
- **A restart loses nothing.** A step that fell due while no process ran is run by the next one to start.
- **Once, with several replicas.** Every replica looks for due steps once a second. The one that runs a step holds the row and moves its timer in the same transaction, and the others skip it.
- **A reload applies to escalations in progress.** The next step that runs is the next step of the policy as it is then. A timer that is already running keeps the timeout it started with. If the policy has left the configuration, escalation ends with an `escalation_exhausted` event that says so.
- A step that fails to run, for example because the database is unreachable, changes nothing and is tried again thirty seconds later.

## On the timeline

| Event | Written when |
|---|---|
| `escalated` | A step ran. The event holds the policy, the step and how many there are, the pass and how many there are, the timeout, everyone who was `notified` (target, user, integration and destination) and everyone who was `skipped` (target, user, integration and reason). |
| `escalation_exhausted` | Every step ran, as often as the policy repeats, and an alert is still firing; or the policy left the configuration |
| `repaged` | The group was still not resolved `repage_after` after its escalation stopped, and is paged again. The event holds the policy, the interval (`repage_after`), how many times the group has been paged again (`repage`) and what the escalation had become (`was`: `acknowledged` or `exhausted`). |
| `notification_silenced` | A step or a re-page waited for a silence. The event holds the silence and when it ends. |
| `notification_inhibited` | A step or a re-page waited for an inhibition. The event holds the rule and the source alert. |
| `notification_in_maintenance` | A step or a re-page waited for a maintenance window. The event holds the window, its reason and when the occurrence ends. |
| `not_notified` | The group has no policy to run: the configuration had no `routing` block when it opened, or its policy has left the configuration |

```json
{
  "policy": "platform-default", "step": 2, "steps": 3, "pass": 1, "passes": 3, "timeout": "10m",
  "notified": [
    {"target": "team platform", "user": "grace@example.com", "name": "Grace Hopper", "integration": "slack", "integration_id": "…", "destination": "U0123ABCDEF"},
    {"target": "channel #platform-alerts", "integration": "slack", "integration_id": "…", "destination": "#platform-alerts"}
  ],
  "skipped": [
    {"target": "team platform", "user": "linus@example.com", "name": "Linus Torvalds", "integration": "slack", "integration_id": "…",
     "reason": "the person has no linked account for this integration", "not_connected": "Slack", "shown_as": "Linus Torvalds (Slack not connected)"}
  ]
}
```

Each notification that a step queues is then delivered, retried and recorded like any other ([[notifications]]).
