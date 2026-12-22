---
title: Notes on alerts
tags: [processing, reference]
date: 2026-12-21
---

A note is a line or a paragraph that a person writes on an alert, or on a whole alert group: "rebooting db1", "rack 4 lost power, facilities are on it", "caused by the deploy at 14:02". Notes are runtime state. People write them in the [[web#Alerts|web interface]], from [[slack|Slack]] and through the API; they are not part of the configuration files.

## Writing a note

| Where | How |
|---|---|
| Web interface | The **Notes** card of an alert's page: type, choose whether it is about the alert or the whole group, **Add the note**. |
| Slack | **Add note** on the message of a group opens a form. The note is on the whole group. |
| API | `POST /api/v1/alerts/{id}/notes` or `POST /api/v1/alert-groups/{id}/notes` with `{"body": "…"}` ([[api#Notes]]). |

A note is 1 to 2000 characters; the space around it is dropped. A note can be written whatever the state of the alert, resolved included: what was found is often written down afterwards.

**Who may write one.** Whoever can see and act on the alert: every member, as for acknowledging. Beacon does not scope alerts by team, so notes are not scoped by team either; a note is read by everyone who can sign in to Beacon, and by everyone who can read the messages about the group. From chat, only a person whose chat account is linked to a Beacon user ([[access#Chat accounts]]): a note is signed by its author, and an account that belongs to nobody could not edit or delete what it wrote.

**Who may change one.** Only its author edits it: the same user, from the web interface, the API or chat, or the same API token. Its author or an admin deletes it; anybody else gets `403`. Every note in an answer lists the `actions` the person who asks may take: `edit` for the author, `delete` for the author and admins, `purge` for admins.

**Purging.** Deleting a note takes it off the alert and out of the messages, but the timeline keeps what it said (below), so that a note cannot be quietly rewritten. For a secret that was pasted into a note, or for abuse, an admin **purges** it: the note and every earlier text of it on the timeline are erased, deleted notes included, and the timeline records who purged it (`POST /api/v1/notes/{id}/purge`, or **Purge** on the alert's page). A purge cannot recall copies that already left Beacon: emails, outbound webhook deliveries, summaries that were posted, Slack or Discord exports and database backups keep what they received. Rotate a pasted secret anyway.

## On the timeline

Adding, editing, deleting and purging a note each write an event on the alert's timeline ([[alert-lifecycle#Timeline]]), with who did it and when:

| Event | Data |
|---|---|
| `note_added` | `note_id` |
| `note_edited` | `note_id`, and `was`: the text the edit replaced |
| `note_deleted` | `note_id`, and `was`: the text the note had |
| `note_purged` | `note_id` |

So the timeline is an audit trail: it shows every earlier text of a note and who changed it ("Note edited by Grace Hopper. Was: …"). The current text is the note's; the web interface shows it at `note_added`, and "This note was deleted." there once the note is gone. A purge removes `was` from every event of the note and marks them `purged: true`.

A note on a group is on the timeline of every alert of the group; a note on an alert is on that alert's.

## In the messages

A note on a group that people were told about is told at once to the messages that are edited in place in a channel, in Slack and Discord ([[notifications#Groups]]): the message is updated to show it, and a deleted note leaves the message. A note is not worth a new message, so it sends no email, no outbound webhook request and nothing to a person who was paged directly: those show the notes the next time the group changes. A note on a group nobody was told about yet is shown in its first message.

| Channel | What it shows |
|---|---|
| [[slack|Slack]] | The three newest notes, with author and time, below the alert, and how many older ones the alert's page has. |
| [[discord|Discord]] | The same, in a **Notes** field of the embed. |
| [[email]] | The three newest notes, with author and time, in the next email about the group. |
| [[outbound-webhook|Outbound webhook]] | The twenty newest notes in `notes`, with `notes_omitted` for the rest, in the next request about the group. |
| [[summaries|Summaries]] | The newest note of each listed alert, clipped. |

A note on an alert that a silence hides is not shown in messages, like the alert. A note is typed by a person and is treated like the text of an alert: escaped for each service, so it cannot mention anyone, add a link that hides its address, or add a header to an email.

## How it works with several replicas

A note is a row of `alert_notes` ([[configuration-and-data-model]]), written with its timeline event, and with the update it causes queued, in one transaction. An edit, a delete or a purge locks the note's row first, so two replicas cannot both change it. Nothing about notes is held in a process.
