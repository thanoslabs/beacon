-- +goose Up
-- The Slack user groups that follow who is on call: one row per group that
-- a schedule of the configuration names. It remembers whom Beacon put into
-- the group, so that Slack is asked only when that changes, and lets one
-- replica at a time change the group. See docs/slack-user-groups.md.
CREATE TABLE slack_user_groups (
    integration_id  uuid        NOT NULL REFERENCES integrations (id),
    group_id        text        NOT NULL,
    -- The Slack user IDs that Beacon set last, in order. Null when that is
    -- not known: before the first time, and from the moment a change is
    -- asked for until Slack has confirmed it.
    members         text[],
    -- Who is on call and could not be put into the group, as the log said
    -- last, so that it says so once. Empty when there is nothing to say.
    skipped         text        NOT NULL DEFAULT '',
    -- When a failed update may be tried again.
    next_attempt_at timestamptz NOT NULL,
    -- Set while a replica asks Slack; no other does until it has passed.
    claimed_until   timestamptz,
    attempts        integer     NOT NULL DEFAULT 0,
    synced_at       timestamptz,
    last_error      text,
    PRIMARY KEY (integration_id, group_id)
);

-- +goose Down
DROP TABLE slack_user_groups;
