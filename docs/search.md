---
title: Search
tags: [interface, api]
date: 2026-12-22
---

One box finds what Beacon knows about: alerts, the notes on them, people, and what the configuration defines. It is the box of the home page of the [[web|web interface]], which **Cmd+K** on Apple devices (**Ctrl+K** elsewhere) opens from any page that is not being typed in, and the route `GET /api/v1/search` of the [[api]].

![The search of the home page](images/web/home-search-light.png)

## What it finds

The text is found anywhere, in any case, in:

| Kind | Where |
|---|---|
| Alerts | the names and values of their labels (`alertname` is the title), the values of their annotations, and the name of their source |
| Notes | the text of a note that is not deleted ([[notes]]) |
| People | the name and the email address of a user whose account is not disabled |
| Teams | the name and the display name |
| Schedules | the name and the team |
| Escalation policies | the name |
| Routing rules | the name, the service and the team |
| Maintenance windows | the name, the reason and the matchers of a window in force or to come, of the files or of people ([[maintenance-windows]]) |
| Inhibition rules | the name ([[inhibition]]) |
| Sources and integrations | the name and the type |

At most five results of each kind are answered (`limit`, up to 20), in that order of kinds: alerts and notes newest first, the others with an exact match first, then a match at the start, then one inside. `%` and `_` are only characters.

In the app, the arrow keys move through the results, **Enter** opens one and **Escape** closes the list, then empties the box. While the results on show are still those of what was typed before, Enter opens nothing. An alert and a note open the alert's page; a schedule its page; anything else the page of its kind, scrolled to the object.

## What it never answers

Search answers what the other routes of the API answer to a member, and nothing more:

- the same to a member, an admin and an API token, so that nobody learns through it what they could not read otherwise; what other routes answer to admins only, such as the listed team members who are not users yet and API tokens, is never searched;
- never a credential, a reference to one (`{env: ...}`), the address of an outbound webhook, or a calendar feed: search does not read them;
- never the text of a deleted note, which only the alert's timeline keeps ([[notes]]).

## Bounds

The text is 1 to 200 characters, without the character NUL; spaces around it are ignored.

Alerts, notes, people and maintenance windows are read from Postgres at once, each in a read-only transaction of its own whose statements Postgres cancels after two seconds (`statement_timeout`). A kind that is slow therefore costs the others nothing, and the work stops in Postgres too, rather than going on for nobody once the answer has left. A kind that could not be searched in time is left out, and the answer says `"complete": false`; what the configuration defines is always answered. A search of alerts walks them newest first and stops at the limit, so a word that many alerts have is answered at once; a word that none has reads them all, which the bound keeps short. Searches together hold at most a quarter of Beacon's database connections (`--database-max-conns`, at least one), however many people search at once, so that alerts, escalations and notifications keep the rest; a kind that cannot have a connection within the two seconds is left out in the same way. A request whose client goes away is not a failure: it is answered at once, logged as information and recorded with the status 499, and the reads it started end by their own time bound, without costing the pool a connection.

Search uses `ILIKE`, with no index of its own. A trigram index would make a word that no alert has cheap, but it needs the `pg_trgm` extension, which only a privileged role may create: a migration that creates it would stop Beacon from starting where its role may not ([[requirements]]).

Search keeps nothing between requests. Every replica answers from Postgres and from the configuration it applied, so replicas answer alike once a reload has reached them all ([[replicas]]).

## The answer

```json
{
  "results": [
    {"kind": "alert", "id": "6f1c…", "title": "DiskFull", "detail": "Disk is full on db1", "alert_id": "6f1c…", "status": "firing", "team": "platform"},
    {"kind": "schedule", "id": "platform-primary", "title": "platform-primary", "detail": "Team platform, Europe/London", "alert_id": null, "status": null, "team": "platform"}
  ],
  "complete": true
}
```

`id` is the identifier of an alert, a note, a user or a maintenance window created through the API, and the name of anything the configuration defines. `alert_id` is the alert whose page shows the result; `team` is the team that routing gave an alert, the team of a schedule or a routing rule, or the first team of a person. [[api-reference]] has the schema.
