---
title: Shift swaps
tags: [schedules, api]
date: 2026-12-17
---

Somebody is on call next week and cannot be. They offer the shift, a colleague takes it, perhaps for a shift of their own, and the schedule follows. Nobody edits a file and nobody has to add two overrides by hand.

Offer a shift on the page of its schedule in the web interface, under **Swaps**, or through the [API](#api).

> [!important] Beacon sends no message about swaps
> Nobody is told when a shift is offered, accepted or cancelled. Tell the other person yourself. What was agreed is on the page of the schedule.

## How it works

1. **You offer** a shift of yours that has not begun, or a part of one, to one named member of the rotation or to all of them. Nothing changes yet: the shift stays yours until somebody accepts.
2. **Another member accepts.** From that moment the plan has them on call for that time. It shows in who is on call, in the calendar of the schedule and in [[calendar-feeds]], and escalation pages them.
3. **Either of you can cancel** until the swap begins.

An offer that nobody accepts ends when the time it offers begins, and the shift stays with whoever offered it.

### A shift in return

When you offer a shift you can tick **I will take a shift in return** and give the dates between which you will. Whoever accepts may then give you a shift of theirs, or part of one, that lies fully inside those dates and begins at least 24 hours after they accept.

**That is your consent, and you are not asked again.** The swap takes effect when it is accepted. The page of the schedule then says at the top which time you were given. So choose dates on which any shift would suit you, and look at the page at least once a day while the offer is open: Beacon does not tell you, and the 24 hours are there so that you can find out in time. Either of you can still cancel before the first of the two shifts begins.

It is off unless you tick it. Whoever accepts can also give nothing in return. They cannot give you anything once you have left the rotation.

### Cancelling

- **Both sides go together.** Cancelling an accepted swap undoes both, and the schedule is as if the swap had never been made. An ordinary override that lies on top of it stays in force. Once the first of the two shifts has begun, neither can be cancelled.
- **Who can cancel**: the two people of the swap, and nobody else, admins included. A person to whom a shift is offered by name can also turn it down.
- **Tell the other person.** Either of you can cancel until the last minute, and then the other one is on call again without having heard of it.
- **When time of a swap was passed on** in a later swap, the first one cannot be cancelled, because one side of it would stay with the third person. Cancel the later one first; its two people can do that. This also holds when the later swap was about time that somebody had through an ordinary override on top of the first.
- **When it is too late**, or when somebody else has to step in, add an override. It lies on top of the swap ([[schedules#Overrides]]).

### What a swap never does

- **It never changes a shift that has begun or ended.** Such a shift cannot be offered or given. An override can cover the rest of a shift in progress.
- **It never moves the rotation.** The order and the handoffs stay as they are; a swap is about the time it names.

### What you can offer

Time on which **you will be on call**, as the plan stands now. That includes time you have through an override or through an earlier swap, so a shift you took can be offered on. Beacon checks it again when somebody accepts: if an override or a changed rotation has put somebody else on call in the meantime, the swap is refused. The same time cannot be offered twice at once.

Whoever accepts must be a member of the rotation, or of the changed rotation that is about to take over. For anybody else there are overrides.

A swap stays as it was agreed when the rotation changes afterwards, like every override. When the schedule is removed from the files, its open offers and the swaps that have not begun end with it, and they do not come back when the schedule does. When you change a rotation, look at the swaps to come on the page of the schedule.

## How it is stored

An accepted swap is carried out by [[schedules#Overrides|overrides]], one for each side, which name the swap (`swap_id`). Everything that knows overrides therefore knows swaps, and the shifts are recorded like those of any override. Such an override cannot be removed by itself, because the other side would be left over.

Beacon keeps every offer, with who made it, who accepted it and who cancelled it, and when. A swap that ended because its schedule was removed has `cancelled_at` and no `cancelled_by`. `?past=true` lists them, and each change is logged.

## API

```
GET    /api/v1/schedules/<name>/swaps                the open offers, and the accepted swaps that are not over
GET    /api/v1/schedules/<name>/swaps?past=true      those, and the expired, cancelled and ended ones
POST   /api/v1/schedules/<name>/swaps                offer a shift
POST   /api/v1/schedules/<name>/swaps/<id>/accept    accept an offer
DELETE /api/v1/schedules/<name>/swaps/<id>           withdraw an offer, turn one down, or cancel a swap
```

Every signed-in user and every API token can list swaps. **Only a person can offer, accept and cancel**: an API token has no shifts, and is answered `403`. The list is paged with `limit` and `cursor` ([[api#Conventions]]).

To offer a shift, as someone signed in:

```json
{
  "starts_at": "2026-12-28T09:00:00Z",
  "ends_at": "2027-01-04T09:00:00Z",
  "offered_to": "grace@example.com",
  "return_within": {"starts_at": "2027-01-04T00:00:00Z", "ends_at": "2027-02-01T00:00:00Z"},
  "reason": "away for the new year"
}
```

| Field | Required | Meaning |
|---|---|---|
| `starts_at`, `ends_at` | yes | The time that is offered, in RFC 3339 form. In the future, within a year from now, and at most a year long. |
| `offered_to` | no | Email address of the one member who may accept. Without it any member may. |
| `return_within` | no | The dates between which you take a shift in return. Without it you take none. |
| `reason` | no | Why, at most 500 characters |

To accept, send nothing, or the time you give in return, which begins at least 24 hours from now:

```json
{"return": {"starts_at": "2027-01-11T09:00:00Z", "ends_at": "2027-01-18T09:00:00Z"}}
```

An offer is answered with `201`, and an acceptance with `200`. Both answer the swap:

```json
{
  "id": "7a3c5a0e-52d8-4c56-8a0d-1f6f0f6a2b11",
  "schedule": "platform-primary",
  "offered_by": "ada@example.com",
  "offered_to": "grace@example.com",
  "starts_at": "2026-12-28T09:00:00Z",
  "ends_at": "2027-01-04T09:00:00Z",
  "return_within": {"starts_at": "2027-01-04T00:00:00Z", "ends_at": "2027-02-01T00:00:00Z"},
  "reason": "away for the new year",
  "created_at": "2026-12-17T10:12:00Z",
  "accepted_by": "grace@example.com",
  "accepted_at": "2026-12-17T11:40:00Z",
  "return": {"starts_at": "2027-01-11T09:00:00Z", "ends_at": "2027-01-18T09:00:00Z"},
  "cancelled_by": null,
  "cancelled_at": null,
  "state": "accepted",
  "actions": ["cancel"]
}
```

`state` is `offered`, `accepted`, `expired` (nobody accepted in time) or `cancelled`. `actions` is what whoever asks may do to the swap now: `accept`, `cancel`, both or neither. `DELETE` answers `204`, also when the swap was cancelled before.

| Status | Meaning |
|---|---|
| `400` | The request is wrong. `error` says why and `field` names the part at fault. |
| `401` | No valid session or token |
| `403` | You are not somebody who may do this, or the request came from another site in a browser |
| `404` | No schedule has this name, or it has no swap with this identifier |
| `409` | It is too late: the offer was accepted, cancelled or has expired, the swap has begun, its time was passed on in a later swap, or the schedule has changed since |
| `413` | The body is larger than 16 KiB |

> [!note] Upgrading
> Wait with swaps until every replica runs a release that has them. An older one knows the overrides of a swap and not the swap, so it would let somebody remove one side alone.
