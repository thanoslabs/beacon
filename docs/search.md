---
title: Search
tags: [interface, api]
date: 2026-12-22
---

One box finds what Beacon knows about: alerts, the notes on them, people, and what the configuration defines. It is the box of the home page of the [[web|web interface]], which **Cmd+K** (or **Ctrl+K**) opens from any page, and the route `GET /api/v1/search` of the [[api]].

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

In the app, the arrow keys move through the results, **Enter** opens one and **Escape** closes the list, then empties the box. An alert and a note open the alert's page; a schedule its page; anything else the page of its kind, at the object.

## What it never answers

Search answers what the other routes of the API answer to a member, and nothing more:

- the same to a member, an admin and an API token, so that nobody learns through it what they could not read otherwise; what other routes answer to admins only, such as the listed team members who are not users yet and API tokens, is never searched;
- never a credential, a reference to one (`{env: ...}`), the address of an outbound webhook, or a calendar feed: search does not read them;
- never the text of a deleted note, which only the alert's timeline keeps ([[notes]]).

## Bounds

The text is 1 to 200 characters. The reads of Postgres take at most two seconds together: a kind that could not be searched in that time is left out, and the answer says `"complete": false`; what the configuration defines is always answered. A search of alerts walks them newest first and stops at the limit, so a word that many alerts have is answered at once; a word that none has reads them all, which the bound keeps short.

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

`id` is the identifier of an alert, a note, a user or a maintenance window created through the API, and the name of anything the configuration defines. `alert_id` is the alert whose page shows the result; `team` is the team of a schedule or a routing rule, or the first team of a person. [[api-reference]] has the schema.
