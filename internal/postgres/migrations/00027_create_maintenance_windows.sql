-- +goose Up
-- Maintenance windows that people create through the API: runtime state, like
-- silences. The windows of the configuration files are not stored; Beacon
-- reads them from the files. See docs/configuration-and-data-model.md.
CREATE TABLE maintenance_windows (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    -- A list of {label, operator, value}; all must match.
    matchers         jsonb       NOT NULL,
    -- The first occurrence. A window that repeats has occurrences of the
    -- same length, beginning at the same time of day in time_zone.
    starts_at        timestamptz NOT NULL,
    ends_at          timestamptz NOT NULL,
    -- NULL for a window that does not repeat.
    repeat           text,
    -- No occurrence begins after this, when it is set.
    repeat_until     timestamptz,
    time_zone        text        NOT NULL DEFAULT 'UTC',
    reason           text        NOT NULL,
    -- The author: the user who created it, or the API token it was created
    -- with. Exactly one is set.
    created_by       uuid        REFERENCES users (id),
    created_by_token uuid        REFERENCES api_tokens (id),
    created_at       timestamptz NOT NULL DEFAULT now(),
    -- Ending a window early sets this to the time it was ended. Nothing of
    -- the window applies from then on.
    ended_at         timestamptz,

    CONSTRAINT maintenance_windows_period_check CHECK (ends_at > starts_at),
    CONSTRAINT maintenance_windows_repeat_check CHECK (repeat IN ('daily', 'weekly')),
    CONSTRAINT maintenance_windows_author_check CHECK (num_nonnulls(created_by, created_by_token) = 1)
);

-- What a group's next notification, and an escalation's next step, waits
-- for besides a silence: the maintenance windows that keep its alerts quiet,
-- by key, such as "maintenance:<id>". It says what the timeline has been told
-- already, and lets a window that ends early wake what waits for it.
ALTER TABLE alert_groups ADD COLUMN waiting_for text[] NOT NULL DEFAULT '{}';
ALTER TABLE escalations ADD COLUMN waiting_for text[] NOT NULL DEFAULT '{}';

-- Waking looks through the few rows that wait for something.
CREATE INDEX alert_groups_waiting_for_idx ON alert_groups (id) WHERE waiting_for <> '{}';
CREATE INDEX escalations_waiting_for_idx ON escalations (alert_group_id) WHERE waiting_for <> '{}';

-- +goose Down
DROP INDEX escalations_waiting_for_idx;
DROP INDEX alert_groups_waiting_for_idx;
ALTER TABLE escalations DROP COLUMN waiting_for;
ALTER TABLE alert_groups DROP COLUMN waiting_for;
DROP TABLE maintenance_windows;
