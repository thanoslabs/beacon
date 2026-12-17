---
title: Slack user groups
tags: [slack, schedules, configuration]
date: 2026-12-17
---

People in Slack want to write `@db-oncall` and reach whoever is on call, without looking anybody up. A schedule can name a Slack user group, and Beacon then keeps its members equal to who is on call.

```yaml
schedules:
  - name: database-primary
    team: database
    time_zone: Europe/London
    rotation: {members: [ada@example.com, grace@example.com], shift_length: 1w, handoff: {day: monday, time: "09:00"}}
    slack_user_group:
      integration: slack
      id: S0123456789
```

| Field | Required | Meaning |
|---|---|---|
| `integration` | yes | The Slack integration of the workspace that has the group. One group belongs to one integration: naming the same ID under two is refused. |
| `id` | yes | The ID of the group, which starts with `S`. It is not the handle: a handle can be renamed. |

> [!note] Upgrading
> Add `slack_user_group` once every replica runs a release that has it. An older one refuses a file with a setting it does not know.

## Set it up

1. **Create the group** in Slack with the handle you want, and put somebody in it. Beacon does not create groups. Use a group for this alone: Beacon replaces all of its members.
2. **Find its ID.** Open the group in Slack and copy its ID from the menu, or take it from the address of the group in a browser. Slack moves such things from time to time; the ID always starts with `S`.
3. **Add the scope `usergroups:write`** to the app under *OAuth & Permissions*, and reinstall the app. The manifest in [[slack]] leaves it out, because most installs do not need it.
4. **Let the app change user groups.** A workspace can limit who may create and change them. Beacon's app is a member like any other, so the setting must allow everyone; otherwise Slack answers `permission_denied`.
5. **Name the group** in the schedule and reload Beacon. It sets the members within a few seconds, and logs `Slack user group updated`.

User groups need a paid plan of Slack.

> [!warning] Organisation-wide apps
> An app that is installed for a whole Enterprise organisation must say which workspace a group is in. Beacon does not send that, so such an app cannot be used here. Install the app in the workspace that has the group.

## What Beacon does

- **Every five seconds** Beacon compares each group with who is on call, and asks Slack for a change only when they differ. So the group follows a handoff, an override that starts, ends or is removed, and anything else that changes who is on call, within about five seconds.
- **Several schedules may name the same group.** Everybody on call for any of them is then in it, which suits a primary and a secondary.
- **A person with no linked Slack account is left out.** Beacon logs a warning that names them, once each time that comes up. They are added within seconds of being linked ([[access#Chat accounts]]).
- **When nobody can be put into the group it is left as it is**, because Slack allows no empty group. That happens when the schedule has a gap in coverage, or nobody on call is linked. The last person on call then stays in the group, so a mention still reaches someone. Beacon logs a warning, and counts it as `nobody` in the metric below.
- **A change that fails is tried again**, after ten seconds at first and then at growing intervals of up to five minutes, and no sooner than Slack asks. An error that somebody has to fix in Slack, such as a missing scope, is tried every ten minutes and after every reload. When Slack refuses the people themselves, the next person on call is tried at once.
- **One refused person holds up a shared group.** Slack's documentation does not say whether the others are put in then, or whom it refused. Beacon does not guess, so while that person is on call the others may be missing from the group too. The log has Slack's error and the group.
- **A request whose fate is unknown is made up for.** A request can time out here and still be carried out by Slack later, after a newer one. After such a failure Beacon sends the members once more, two minutes after the next success. This makes it very unlikely that an old request has the last word. It cannot rule it out, because Slack has no way to withdraw a request or to put two in order.
- **A change that somebody makes to the group in Slack stays** until who is on call changes next. Beacon does not read groups.
- **Replicas must have the same configuration.** While one replica has a newer file than another, as during a rollout, they can disagree about a group: each sets it as its own file says, or one of them does nothing because the other removed the group. That ends once all have the same file.
- **A group that leaves the configuration stays as it is** in Slack, with its last members.

Nobody is paged through a user group. Beacon pages the person on call by itself, as the escalation policy says ([[escalation]]), whether or not the group is up to date.

## Watch it

`beacon_slack_user_group_updates_total` counts the changes by `integration` and `result`: `success`, `failure` and `nobody`. The example rule `BeaconSlackUserGroupFailing` fires when every change through an integration keeps failing ([[metrics#Alerting on Beacon itself]]). It looks at an integration as a whole, so a group that always fails is hidden by another that succeeds. The log names the group.

| Error in the log | What to do |
|---|---|
| `missing_scope` | Add `usergroups:write` and reinstall the app |
| `permission_denied` | Allow everyone in the workspace to change user groups |
| `no_such_subteam` | Check the ID. It must be of a group in the workspace of this integration. |
| `invalid_users`, `failed_for_some_users` | Slack does not take one of the people, for example because their account is deactivated or a guest's |
| `subteam_max_users_exceeded` | The group has more members than Slack allows. Name it in fewer schedules. |
| `plan_upgrade_required` | User groups need a paid plan |
