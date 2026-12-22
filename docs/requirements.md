---
title: Requirements
tags: [planning, requirements]
date: 2026-11-16
---

Beacon is an open-source alerting and on-call platform. It takes alerts from Prometheus-style sources and gets them to the right on-call person, with schedules, escalation and acknowledgement in one tool that is easy to run.

Each requirement is marked **MVP** (needed for the first usable release) or **Later** (a planned enhancement, not a commitment to order).

## Principles

- **Five minutes to the first page.** A new user gets from `docker compose up` to a test page in Slack or Discord in about five minutes, and sees and acknowledges the alert in the web interface, with no secret to make but the chat app's own. Acting on the page from chat needs Beacon to be reachable from the chat service, and acknowledging from chat needs sign-in through an identity provider; neither is part of those five minutes.
- **Configuration as code first.** Sources, integrations, teams, routing and escalation policies are defined in YAML files that live in version control. The database holds users and runtime state.
- **One binary plus Postgres.** Beacon ships as a single Go binary and needs only a Postgres database, so it can scale out without a storage migration.
- **Works with what people already run.** Beacon sits behind an existing Alertmanager or Grafana setup; adopting it does not require changing Prometheus.
- **Observable by default.** Beacon exposes its own state as Prometheus metrics, so the same stack that produces alerts can report on how they were handled.

## Ingestion

| Requirement | Phase |
|---|---|
| Alertmanager webhook receiver | MVP |
| Grafana alerting webhook receiver | MVP |
| Generic JSON webhook | MVP |
| Direct Prometheus endpoint (Alertmanager API compatible) | Later |
| Email ingestion | Later |
| Datadog, CloudWatch and Sentry integrations | Later |
| Heartbeat (dead man's switch) checks: an alert when a source stops checking in ([[heartbeats]]) | MVP |

## Processing

| Requirement | Phase |
|---|---|
| Deduplication by fingerprint | MVP |
| Grouping of related alerts | MVP |
| Label-based routing to a team or service | MVP |
| Severity levels | MVP |
| Manual silences | MVP |
| Inhibition ([[inhibition]]) | MVP |
| Scheduled maintenance windows ([[maintenance-windows]]) | MVP |
| Flap detection | Later |
| Correlation of related alerts | Later |

## On-call schedules

| Requirement | Phase |
|---|---|
| Rotations (daily, weekly, custom length) | MVP |
| Overrides | MVP |
| Layered overrides: overrides of a schedule may overlap, and the one created last is in force where they do | MVP |
| "Who is on call now" view | MVP |
| Past shifts are recorded and never recomputed when a schedule definition changes | MVP |
| A changed definition takes effect at the next handoff, or at a stated date, and continues from whoever is on call | MVP |
| Preview command that shows which upcoming shifts a definition change would move | MVP |
| Layered and follow-the-sun schedules | Later |
| Shift swaps: a person offers a shift of theirs, another member of the rotation takes it, and may give one in return ([[shift-swaps]]) | MVP |
| A message to the other person when a swap is offered, accepted or cancelled | Later |
| Subscribable calendar feed per schedule and per person, showing shifts and reflecting changes ([[calendar-feeds]]) | MVP |
| Native Google Calendar sync, for prompt updates when shifts change | Later |
| Sync the current on-call to Slack user groups, named by the schedule ([[slack-user-groups]]) | MVP |
| Sync the current on-call to the groups of other platforms | Later |

> [!note] Stable schedules under code management
> The file states the intent: members, order, shift length and handoff time. The database holds the position: who is on call now and when their shift began. Editing the file therefore never reshuffles shifts that have happened or the shift in progress, and the preview command shows the effect on upcoming shifts before the change is merged.

> [!note] Calendar feeds
> A subscribable iCal feed works in Google Calendar, Outlook and Apple Calendar from one implementation. Google refreshes subscribed feeds slowly, so overrides and swaps can appear late. Native Google Calendar sync is listed separately for that reason.

## Escalation

| Requirement | Phase |
|---|---|
| Multi-step policies with timeouts | MVP |
| Repeat until acknowledged | MVP |
| One page per alert group: a group that has been acknowledged never pages again because of new alerts | MVP |
| Opt-in re-page policy: page again when a group is still unresolved after a stated time, also after it was acknowledged ([#100](https://github.com/thanoslabs/beacon/issues/100)) | MVP |
| Round-robin steps | Later |
| Conditional steps by severity or time of day | Later |

## Notifications

| Requirement | Phase |
|---|---|
| Slack | MVP |
| Discord | MVP |
| Email | MVP |
| Outbound webhook | MVP |
| Retries and delivery tracking | MVP |
| SMS through Twilio | Later |
| Voice calls | Later |
| Teams and Telegram | Later |
| Mobile app with push notifications | Later |
| Recurring summary of alert activity, per escalation policy and for the whole install, so alerts that stay firing are not forgotten ([[summaries]]) | MVP |
| Rich per-user notification rules | Later |

## Alert lifecycle

| Requirement | Phase |
|---|---|
| Fire, acknowledge, resolve and snooze | MVP |
| Auto-resolve when the source resolves | MVP |
| Acknowledge and resolve from Slack and Discord | MVP |
| Acknowledging and snoozing from chat need a chat account that is linked to a Beacon user; anyone who can see the message may resolve | MVP |
| Per-alert timeline of events and notifications | MVP |
| Notes on an alert or a group, from the web interface, the API and Slack, on the timeline and in the messages; only the author edits one, the author or an admin deletes one, the timeline keeps earlier texts and an admin can purge them ([[notes]]) | MVP |
| Incidents with roles and postmortems | Later |
| Status pages | Later |

## Configuration

Beacon separates what is provisioned from what happens at runtime. Provisioned objects are defined as code and are read-only in the UI. Runtime state lives in Postgres and is changed through the UI, the API and chat.

| Kind | Managed as | Examples |
|---|---|---|
| Provisioned | Code | Sources, notification integrations, routing rules, escalation policies, teams, schedule rotations |
| Runtime | Database | Users, alert state, acknowledgements, snoozes, silences, schedule overrides, notification history |

| Requirement | Phase |
|---|---|
| Declarative YAML configuration files for all provisioned objects | MVP |
| Validation command that checks configuration without applying it, for use in CI | MVP |
| Reload configuration without restart | MVP |
| Clear errors that name the file, object and field at fault | MVP |
| Terraform provider | Later |
| Kubernetes CRDs | Later |
| Optional UI editing of provisioned objects, for installs that do not use files | Later |

## Interface

| Requirement | Phase |
|---|---|
| Web UI, built as a separate single-page app on the REST API, to view alerts, schedules and escalation policies, and to act on runtime state (acknowledge, snooze, silence, override) | MVP |
| REST API for runtime state and read access to provisioned objects | MVP |
| A home page that says at a glance whether anything needs a person, and one search over alerts, notes, people and the configuration ([[search]]) | MVP |
| API tokens | MVP |
| CLI | Later |

## Access

| Requirement | Phase |
|---|---|
| Sign-in through OAuth 2.0 and OpenID Connect | MVP |
| Users stored in the database, created on first sign-in | MVP |
| Admin and member roles, mapped from identity provider roles or groups | MVP |
| Team membership mapped from identity provider groups | MVP |
| Teams defined in configuration with a list of users; a listed user who does not exist is skipped and logged as an error | MVP |
| Link each user to their Slack and Discord identity | MVP |
| Bootstrap admin account for installs with no identity provider | MVP |
| SCIM provisioning, so users and groups sync without a sign-in | Later |
| Local users with passwords, managed in the UI | Later |
| Fine-grained RBAC | Later |
| Audit log | Later |
| Multi-tenancy | Later |

## Deployment

| Requirement | Phase |
|---|---|
| Single Go binary | MVP |
| Docker image | MVP |
| Postgres as the only required dependency | MVP |
| Docker Compose file that starts Beacon and Postgres together | MVP |
| Stateless server process, so more replicas can be added later | MVP |
| Frontend assets embedded in the binary for releases, so an install is still one binary | MVP |
| Self-monitoring dead man's switch: pings an outside service while Beacon is healthy ([[dead-mans-switch]]) | MVP |
| High availability with multiple replicas ([[replicas]]) | MVP |

## Metrics and insight

Beacon exposes a Prometheus `/metrics` endpoint. It covers both how Beacon is running and how alerts are being handled, so teams can build dashboards and alerts in the tools they already use before Beacon has any built-in reporting.

| Requirement | Phase |
|---|---|
| Operational metrics: ingestion rate, notification successes and failures by channel, queue depth, API latency | MVP |
| Alert-handling metrics: alerts by team, service and severity; time to acknowledge and time to resolve as histograms; escalations | MVP |
| On-call metrics: current on-call per schedule; pages per person ([[metrics#On-call load]]) | MVP |
| Example Grafana dashboard and alert rules for Beacon itself, shipped with the project and checked in CI | MVP |
| Built-in reports: noisiest alerts, on-call load, trends | Later |

> [!warning] Label cardinality
> Metric labels are limited to bounded sets such as team, service, severity and integration. Two metrics name a person, by the identifier of the user, which is bounded by the number of users. Alert names and alert identifiers are not used as labels.

## Migration

| Requirement | Phase |
|---|---|
| Import from Alertmanager configuration | Later |
| Import from Opsgenie, PagerDuty and Grafana OnCall | Later |

## Decisions

| Decision | Choice | Reason |
|---|---|---|
| Relationship to Alertmanager | Sit behind it for the MVP; replace it later | Adoption needs no change to an existing Prometheus setup |
| Source of truth for configuration | Code for provisioned objects (sources, integrations, routing, escalation policies); the database for runtime state | Changes are reviewed and versioned, and alert state stays queryable |
| Notification channels in the MVP | Slack and Discord first, with email and outbound webhook; SMS and voice later | Chat is where teams already respond, and it avoids a paid provider at the start |
| Storage | Postgres from the start | Scalability is accounted for from the beginning, with no later migration |
| Helm chart | Not planned. Beacon ships a container image and a Compose file; how it is deployed on Kubernetes is left to the operator | Operators who run Kubernetes usually have their own way of managing charts, and the image, the probes and a configuration directory that a ConfigMap can fill are what they need from Beacon |
| Incident management | Out of scope for now | It is a separate product; the gap is in alerting and paging |
| Users and teams | Users live in the database; teams are defined in configuration as lists of users, and unknown users are skipped and logged | People come and go through the identity provider, while team structure is reviewed like other configuration |
| Authentication | OAuth 2.0 and OpenID Connect first, with roles and team membership mapped from the provider's roles and groups | Access follows the organisation's existing identity provider |
| Configuration format | YAML | It is what the Prometheus audience already uses |
| Frontend | A separate single-page app that uses the REST API | The API is exercised by a real client from the start |
| Frontend stack | React and TypeScript, built by Vite, with the types of the API generated from its OpenAPI description; CI fails when they are stale | Mainstream tools that contributors know, and an app that cannot drift from the API without failing to compile |
| Shipping the frontend | Built into the binary. The route that serves it is public and takes every `GET` outside `/api/` and `/auth/`; unknown addresses there still answer `401` as JSON. A binary can be built without it, and says so | An install stays one binary plus Postgres. The page and its scripts are the same for everyone and hold nothing of an install, and a developer who works on Go needs no Node |
| What the browser holds | The session is a cookie that scripts cannot read; the app keeps no credential in browser storage, loads nothing from another host, and is served with a Content-Security-Policy that allows no inline script | The app shows text that whoever can send an alert wrote, so a mistake in rendering must not become a stolen session |
| Paging again | One page per alert group. New alerts that join an acknowledged group, or one whose policy ran out, update its messages and page nobody. A snooze that runs out pages again. A policy may opt in to paging again (`repage_after`, #100): the interval counts from when someone took the group, or from when the policy ran out while nobody has, an acknowledged group gets the first step again and an unanswered one the whole policy, and a snooze or a silence is respected | Whoever acknowledged a group has taken the problem; being paged for every further alert of it is how people learn to ignore pages. Where a problem that is taken and then forgotten costs more than a repeated page, the team says so in its policy |
| Heartbeats | A type of source: its endpoint and token are those of every source, and its alert is routed by the labels of the source. It is watched from its first check-in, and a missed one opens one alert that the next check-in resolves. When no replica has looked for missed heartbeats for 15 seconds, the heartbeats whose check-in was expected by then get their interval and grace again; the interval and grace of the files applied last judge every check-in, and a check-in for a heartbeat that those files do not have is ignored (#151) | A heartbeat needs what a source has, and one way in for machines is easier to secure and explain than two. A source can be configured before the job exists without paging anyone. A check-in sent while Beacon was down was lost, not skipped, but restarting one replica while others watch must not delay a miss; a rollout must not page anyone for a heartbeat whose interval it changed or that it removed |
| Dead man's switch | Each healthy replica pings on its own, and only while no other replica is unhealthy: replicas say in Postgres whether they are healthy, one that has said nothing for a minute no longer counts, one that is starting says nothing until it is healthy or has had 30 seconds, and one that stops cleanly holds back nobody (#148). Healthy means that Postgres answers and that no worker an alert depends on hangs, or has only failed for two minutes; whether a chat service accepts messages is not part of it. The address is a secret | Choosing one replica to ping would need a claim in Postgres, and a ping too many does no harm. One broken replica among healthy ones still loses the alerts that reach it, so the switch must hear of it; one that has vanished gets no traffic and claims no work, and stopping the pings for it would report Beacon down while it works. A process that answers its probes can still page nobody, and a service that refuses messages is a fault that Beacon can report itself. Whoever has the address can keep the switch quiet |
| Alert summaries | Off unless the configuration asks for one. "Still firing" is every alert that is not resolved, so acknowledged, snoozed and silenced alerts are listed and marked. Each summary begins where the last delivered one ended. Slack, Discord and email carry it; an outbound webhook does not | The alerts that are forgotten are the ones that somebody took or silenced. Downtime or a failed delivery must not leave a gap that nobody notices. The webhook payload is a contract about one alert group |
| Slack user groups | The schedule names the group by its ID, and several schedules may share one. Everybody on call for them is in it. When nobody can be put into it, it is left as it is. Beacon compares with what it last set and does not read the group | A handle can be renamed. Slack allows no empty group, and a mention that reaches the last person on call is better than one that reaches nobody. Reading the group needs another scope and a request every few seconds |
| Overlapping overrides | Layered: any override takes precedence over the rotation, the override created last takes precedence over earlier ones for the time they share, and removing it reveals the one beneath | Someone can take an evening out of a colleague's week of cover without anyone having to remove and recreate anything |
| Shift swaps | An accepted swap is a pair of linked overrides, which go together or not at all. Whoever offers says in advance between which dates they take a shift in return, which begins at least 24 hours after the acceptance, and an acceptance takes effect at once. Beacon sends no message about swaps | Everything that knows overrides then knows swaps. A second confirmation would leave swaps half agreed, and the dates are a consent that cannot surprise anyone as long as both can cancel before it begins. Nobody should be put on call within the hour without knowing |
| Who may act from chat | A chat account linked to a Beacon user may acknowledge, snooze and resolve. Any other account that can see the message may resolve only, and is told why when it tries the rest | An acknowledgement says "I have this" and stops escalation, so it must come from someone Beacon knows; a resolution states a fact, and the person who fixed the problem may never have signed in |
| A schedule with nobody on call | A gap in coverage is allowed and is logged as a warning, not an error | Some teams do not want cover at all times, and a rotation whose members have not signed in yet is not a fault |
| Calendar feeds | An address that cannot be guessed, one per person and feed, which its owner can copy again and replace. The token is stored as it is. The feed has names and times only. How far ahead it goes is one setting of the install | A calendar cannot sign in. An address shared by a team could not be replaced without breaking everyone's calendar, and one that is shown once would be replaced for every second device. The token opens the names and times of one feed and nothing else. A stolen backup would let its holder follow that feed until the link is regenerated, which is accepted for an address that people can copy again |
| Outbound webhooks | Every request is signed, with a key the configuration must name, and carries an identifier that is the same in every attempt. Redirects are not followed and link-local addresses are refused; private addresses are allowed. A failure other than a redirect or `410` is retried | A receiver must be able to tell Beacon from anyone who learned its address, and to make a repeat harmless. Receivers are usually internal, so a rule against private addresses would defeat the feature, while the metadata address of a cloud is never a receiver |
| Metric labels | Every label of a Beacon metric is on an allow-list in the code, and its values are fixed in the code or named in the configuration files; `user`, the identifier of a user, is the one exception. HTTP requests are counted by the pattern of the route, and ingest requests by source only when they carried the source's token. A test fails when a metric gains a label outside the list | A label with unbounded values (an alert name, an address, an identifier) costs a Prometheus its memory and its owner their trust in the exporter; a rule that is only written down erodes one metric at a time |
| Global metrics with several replicas | Facts about the whole install (queue depth) are read from Postgres when a replica is scraped, at most once in five seconds and for at most two, and every replica reports them alike: they are read with `max`, never `sum`. When Postgres does not answer they are left out of the scrape, never served stale | The process stays stateless, with no leader to elect for the sake of a gauge; a slow database cannot hang `/metrics`; and a stale "queue is empty" is worse than no answer |
| The `service` label | A service is a metric label only when a routing rule names it. A service that an alert brings in its own `service` label is counted as `other`, and no service as `none` | Rule names are bounded by the configuration; the label of an alert is whatever its sender likes, and one misbehaving sender would otherwise make a series per value |
| Time to acknowledge and time to resolve | Measured from the moment Beacon opened the alert, and observed once per alert: to the first time a person acknowledged or snoozed it, and to its resolution. The first response is a column of the alert's row | The source's start time includes delays Beacon cannot see or change, and an alert that fires again after a snooze was still answered once. A fact of the row is the same for every replica and survives a restart |
| The first run | `docker compose up` works with no setup: the Compose file falls back to a source token and a bootstrap admin password that are published in the repository, publishes Beacon on `localhost` only, and Beacon warns in its log while it runs on them. The quickstart signs in with that password | Five minutes leave no room for making secrets, and the web interface shows nothing without a sign-in. A published credential is safe on a loopback port and nowhere else, so the product says so itself rather than leaving it to a page |
| A test page | `beacon test-alert` sends an alert through a webhook source, like a real one. To page through a chosen policy, the generic webhook payload may name it (`escalation_policy`), which the command's `--policy` uses | A test that takes the real path proves the path. Whoever holds a source's token can already reach any policy that routing leads to, so naming one gives them nothing new, and it spares a second, privileged way of creating alerts |
| Who can read `/metrics` | Open by default, as Prometheus expects of a target, with an optional bearer token (`BEACON_METRICS_TOKEN`). No metric has a person's name, an address, a chat account or anything an alert carried. Who is on call and how often each person is paged are there by the random identifier of the user (#137) | The metrics name teams, schedules, sources and integrations, which is harmless inside a private network and is the operator's call beyond it. On-call load has to be told per person to be of use, and an identifier that takes a session to resolve tells a stranger no name. Requiring a credential by default would break every existing scrape |
| Email and people | A person is reached by email at the address they have in Beacon, with nothing to link. Every notification about a group is a message of its own, in one conversation. An email carries nothing that acts on the alert | The address is the identity the provider vouches for. A sent email cannot be edited. A link that acknowledges would be followed by mail scanners, and a safe one needs a confirmation page, which is the web interface |
| An active incident | What the home page and the favicon call an active incident is an alert that Beacon is paging someone about with nobody responding yet: it is firing, its group's escalation has run a step of its current start and is still waiting or has run out of steps, and nothing keeps the alert quiet: not a silence, a maintenance window or an inhibition, which the next step would wait for. The API answers it as `paging` on each alert, and the mood (`GET /api/v1/mood`) is asleep when no alert is open, calm while alerts are open and none is paging, and alarmed while one is. When the app cannot get the mood, or its answer is old, it shows that it cannot see the alerts, never a mood | Beacon has no incident object (incident management is out of scope), and a page that waits for an answer is what needs a person now. An acknowledged or snoozed alert has someone on it; one that something keeps quiet pages nobody. The rows say what the escalation recorded, and the API asks the pipeline the same question a step asks (`Pipeline.Quiet`), so a silence that begins between two steps counts at once; every replica and every tab agrees. A face that says all is quiet when the app cannot see is worse than none |
| Search | One route, `GET /api/v1/search`, open to members, which answers the same to every role and only what other routes answer a member; never a credential, a calendar feed or a deleted note. It reads Postgres with `ILIKE`, newest first and a few results per kind, each kind at once in a read-only transaction whose `statement_timeout` is two seconds, and leaves out a kind that runs out of time rather than fail. No migration | Every route it draws from is open to members, so the same level and the same answer for everyone cannot leak. A substring is what people type into a search box; full text search would miss `db-prim`, and a trigram index needs the `pg_trgm` extension, which only a privileged role may create: a migration that creates it would keep Beacon from starting where its role may not. Walking the existing index of alerts newest first answers common words at once. A context deadline alone drops the connection and leaves the statement running, so Postgres is given the bound itself, and one slow kind costs the others nothing |
