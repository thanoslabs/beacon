---
title: Inhibition
tags: [processing, reference]
date: 2026-12-21
---

When something broad breaks, a cluster or a data centre or a whole host, the alerts it causes come in a burst: the broad one, and every narrower one beneath it. Inhibition holds the narrower ones back while the broad one is open, as Alertmanager's inhibition does. They are received, stored and shown, marked as inhibited with a link to the alert that inhibits them, and page nobody. One that still fires when the broad alert resolves pages then.

Inhibition rules are part of the configuration files ([[configuration#Inhibition rules]]).

## A rule

```yaml
inhibition_rules:
  - name: cluster-down
    source:
      match: {alertname: ClusterDown}
    target:
      match_re: {severity: "critical|warning"}
    equal: [cluster]
```

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Identity; shown on the timeline and on the alert |
| `source` | yes | `match` and `match_re`, as in a routing rule: the broad alert |
| `target` | yes | The same for the alerts it holds back |
| `equal` | no | Labels whose values the source and the target must share. A label that both lack counts as shared. Without `equal`, a source holds back every target. |

So the rule above reads: while an alert named `ClusterDown` is open, an alert of severity `critical` or `warning` with the same `cluster` label pages nobody. A `ClusterDown` for cluster `a` does not hold back the alerts of cluster `b`.

On each side, `match` takes exact values and `match_re` regular expressions anchored at both ends, and at least one matcher must not match an empty value, as for a silence ([[silences#What a silence is]]). `beacon validate` checks the rules.

## What inhibits what

- **A source inhibits while it is open**: firing, acknowledged or snoozed. Acknowledging the broad alert means somebody has the problem, and that is no reason to page for every alert beneath it. A source that is silenced or in maintenance still inhibits, so silencing the broad alert, or putting it in a maintenance window, also keeps every alert it holds back quiet for as long as it stays open. To let those page, end the silence or the window and resolve or narrow the broad alert, or leave the targets out of the rule.
- **An alert never inhibits itself.** And when an alert matches both the source and the target of a rule, as a `critical` alert does in a rule from `critical` to `critical|warning`, only a source that does not match the target can hold it back. Two such alerts never hold each other back, so a pair of broad alerts still pages.
- **Alerts never hold each other back in a circle.** With a rule from `NetDown` to `DBDown` and another from `DBDown` to `NetDown`, both with `equal: [dc]`, a `NetDown` and a `DBDown` of one data centre both page: a source that the alert itself holds back, directly or through other open alerts (`A` holds back `B`, `B` holds back `C`, `C` holds back `A`), does not count. Otherwise every alert of the circle would wait for another, and nobody would hear of any of them. A circle that forms while an alert is already held back, because the alert that closes it fires later, lets the held alert page at its next look, which can be up to five minutes later (the safety-net recheck below). Beacon follows at most 100,000 links between alerts in one look to find circles; past that it counts every source as part of a circle, and the alerts page rather than wait. Pairs that a rule leaves out because both alerts match both of its sides (two criticals under a rule from `critical` to `critical|warning`) are never followed and do not count towards that bound.
- **Only open alerts are held back.** A resolved alert is never inhibited.
- When several sources inhibit an alert, it waits for the oldest source of the first rule, in the order of the files, that holds it back. When that one resolves, the alert looks again, and waits for the next if there is one.

## What inhibition does

Beacon asks where it asks about silences and maintenance windows: when it is about to notify about an alert group ([[notifications#Groups]]) and before each step of an escalation ([[escalation]]).

| Situation | What happens |
|---|---|
| A target arrives while its source is open | It is stored, `firing`, in its group, and shown in the web interface and the API with the alert that inhibits it. It pages nobody. The group's timeline gets a `notification_inhibited` event that names the rule and the source alert. |
| Some alerts of a group are inhibited and some are not | The group is told about with the alerts that are not. |
| The target resolves while inhibited | Nothing is sent. Nobody was told that it fired. |
| The source resolves, and the target still fires | It pages at the next look, within about a second, as if it had just fired. |
| An escalation is under way when its alerts become inhibited | The next step waits for the source to resolve, then runs. |
| The rule leaves the files, or changes | A reload makes everything that an inhibition held back look again at once. |
| A recurring [[summaries|summary]] is sent | The alert is listed and marked as inhibited. |

An alert that people were told about before its source fired stays in the group's message, and is not taken back: inhibition, like a silence, decides what pages, not what people already know. That is also why the order matters. A narrow alert that arrives before the broad one pages; a `group_wait` of a few seconds ([[configuration#Grouping]]) gives the broad alert time to arrive first, as Alertmanager's own grouping does.

## How it works with several replicas

Nothing is stored about inhibition but what a group or an escalation waits for: the key `inhibition:` and the identifier of the source, in `waiting_for`, the column that maintenance windows use. Whether an alert is inhibited is asked of the open alerts at the moment the notification or the step is decided, under the claim that one replica holds.

Every look for due groups and due steps, once a second on each replica, first makes due whatever waits for a source that has resolved. Resolving the source takes no lock on the groups it held back, and a source that resolves while a group is being decided is seen at the next look. A group or an escalation that an inhibition holds back is also looked at again every five minutes regardless. Each alert pages once, however many replicas run.

The rules are held by each replica in memory, from the files it loaded. **Reload every replica after changing them** ([[configuration#Reload without a restart]]).

## On an alert

Every alert of the API ([[api#An alert]]) has `inhibited_by`: what inhibits it now, or `null`.

```json
"inhibited_by": {"alert_id": "9b2d6c1e-…", "alertname": "ClusterDown", "rule": "cluster-down"}
```

`alertname` is the source's `alertname` label, or `null` when it has none.

## Metrics

`beacon_notifications_held_total{reason="inhibition"}` counts each time a group's notification or escalation began to wait for a source. See [[metrics]].
