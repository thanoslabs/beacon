-- +goose Up
-- The state of each heartbeat source: when it last checked in, and when it
-- counts as missed. A row exists from the first check-in, so a heartbeat
-- that has never checked in is never missed. See docs/heartbeats.md.
CREATE TABLE heartbeats (
    source_id        uuid        PRIMARY KEY REFERENCES sources (id),
    last_check_in_at timestamptz NOT NULL,
    -- The timer: when the heartbeat is missed if nothing checks in before.
    -- Workers take due rows with SKIP LOCKED. Null while the heartbeat is
    -- missed, until the next check-in.
    due_at           timestamptz,
    -- The alert that the miss in progress opened.
    missed_alert_id  uuid        REFERENCES alerts (id),

    CONSTRAINT heartbeats_state_check CHECK ((due_at IS NULL) = (missed_alert_id IS NOT NULL))
);
CREATE INDEX heartbeats_due_idx ON heartbeats (due_at) WHERE due_at IS NOT NULL;

-- +goose Down
DROP TABLE heartbeats;
