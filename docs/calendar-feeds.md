---
title: Calendar feeds
tags: [on-call, calendar]
date: 2026-12-17
---

Beacon publishes on-call shifts as calendar feeds, so that people see them beside their other appointments. A feed is an iCalendar file ([RFC 5545](https://www.rfc-editor.org/rfc/rfc5545)) at an address that a calendar reads again from time to time. There are two kinds:

- **Your shifts**: the shifts of one person, on every schedule.
- **Everyone on a schedule**: who is on call for that schedule, shift by shift.

## Get a link

Open **Account** in the [[web#Calendar links|web interface]]. Under **Calendar links**, choose the shifts to show and press **Create a calendar link**. **Copy** copies the address, as often as you need it.

> [!warning] The link is the key
> A calendar cannot sign in to Beacon, so whoever has the link can read its shifts. Do not post it in a channel. If it got out, press **Regenerate**: the old link stops working at once, and every calendar that used it needs the new one. That works for a schedule that has left the configuration too.

Each person has links of their own, also for a schedule, so regenerating yours does not disturb anyone else's.

## Subscribe

Subscribe to the link. Do not download the file and import it: an import is a copy that never changes.

| Calendar | Where |
|---|---|
| Google Calendar | On a computer: beside **Other calendars**, **Add other calendars**, then **From URL**. Paste the link and press **Add calendar**. The calendar then shows on your phone too. |
| Outlook on the web, Outlook.com | **Calendar**, **Add calendar**, **Subscribe from web**. Paste the link and press **Import**. |
| Apple Calendar on a Mac | **File**, **New Calendar Subscription**. Paste the link and press **Subscribe**. **Auto-refresh**, under **Get Info** of the calendar, says how often it is read. |
| iPhone, iPad | In Calendar: **Calendars**, **Add Calendar**, **Add Subscription Calendar**. Paste the link. |

Google and Outlook on the web read the feed from their own servers, so Beacon must be reachable from the internet for them. Where it is only reachable inside your network, use a calendar that reads the feed from your own device.

### How soon a change shows

The feed is right at the moment it is read. **When it is read is up to the calendar, and Beacon cannot hurry it.**

- **Google Calendar is slow**: expect many hours, sometimes a day or more, before a change shows. Google promises no time, and there is no setting for it and no button that reads the feed again.
- **Outlook** says that an update can take more than 24 hours.
- **Apple Calendar** on a Mac follows its Auto-refresh setting.

So do not rely on a calendar for a swap or an override of today. **On call** in the web interface is always current ([[schedules#Who is on call]]), and pages go to whoever is on call there, whatever a calendar shows.

## What is in a feed

- Shifts of the past 365 days, as they were recorded, and the shifts planned for the next 90 days. The second number is yours to set:

  ```yaml
  calendar_feeds:
    ahead: 180d
  ```

  `ahead` is between one day and 52 weeks. `calendar_feeds` is one group of settings for the whole install, in one file at most. When you upgrade from a release without calendar feeds, add it once every replica runs the new release: an older one refuses a file with a setting it does not know.
- [[schedules#Overrides|Overrides]] are applied: the feed shows who is on call, not who the rotation would have had. A shift with an override in its middle is shown as two pieces with the override between them. An accepted [[shift-swaps|swap]] is applied in the same way; an offer is not shown, because nothing has changed yet.
- The name of the person and of the schedule, the times, and the address of the schedule's page in Beacon. Nothing else: no email address and no reason of an override. Someone whose identity provider sends no name, or an email address as the name, is shown as the part of their address before the `@`.
- Times are in UTC. The calendar shows them in your own zone.
- An entry does not mark you as busy.
- A period with nobody on call has no entry.

Beyond the next handoff a feed is a plan. A change to the rotation changes it, as in [[schedules#Shifts over a period]].

### Changed shifts

Every entry has an identifier (`UID`) that stays the same while the shift changes: when someone else takes it, when the handoff moves to another hour, and when the planned shift becomes a recorded one. The calendar then updates the entry it has and does not add a second. The identifier is made from the schedule and the day on which the shift begins, so moving the handoff to another weekday replaces the entries. Changing the time zone of a schedule can move shifts, past ones too, to another day: an entry may then take the place of its neighbour, until the calendar has read the whole feed again.

## Who can have a link

- Anyone who signs in through the identity provider. The bootstrap admin and API tokens are not people and get none (`403`).
- The links of a user who is disabled in the database stop working. **Beacon does not learn from the identity provider that someone has left**, so their links work until someone removes them:

  ```sql
  DELETE FROM calendar_feeds
  WHERE user_id = (SELECT id FROM users WHERE email = 'ada@example.com');
  ```

- Beacon keeps the token of a link as it is, because the page shows the link again. It opens nothing but the shifts of that feed. Whoever gets hold of a backup of the database can read the feed, with the shifts to come, until the link is regenerated.
- Beacon leaves the token out of its own logs. A reverse proxy in front of Beacon logs the addresses it is asked for unless told otherwise; leave `/api/v1/calendar-feeds/` out there.

## API

| Request | Answer |
|---|---|
| `GET /api/v1/me/calendar-feeds` | `200`, `{"calendar_feeds": [...]}`: the links of whoever is signed in |
| `POST /api/v1/me/calendar-feeds` | `201` and the new link. The body is `{"schedule": "platform-primary"}`, or `{}` for your own shifts. A link that existed for the same shifts stops working. |
| `GET /api/v1/calendar-feeds/<token>.ics` | `200` and the calendar, without a session. `404` for a token that does not exist or was replaced. |

```json
{
  "schedule": "platform-primary",
  "url": "https://beacon.example.com/api/v1/calendar-feeds/bcal_….ics",
  "created_at": "2026-12-17T09:00:00Z"
}
```

`schedule` is `null` for your own shifts. The address starts with `auth.public_url` ([[configuration#Sign-in]]).
