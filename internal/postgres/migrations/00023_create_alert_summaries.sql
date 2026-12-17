-- +goose Up
-- The recurring summaries of alerts: one row per summary of the
-- configuration, which is its timer and its progress. A replica takes a due
-- row under FOR UPDATE SKIP LOCKED and sets claimed_until, so a summary
-- is sent once when several run. See docs/summaries.md.
CREATE TABLE alert_summaries (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    -- The policy whose alerts it is about. Null for the whole instance.
    escalation_policy_id uuid        REFERENCES escalation_policies (id),
    integration_id       uuid        NOT NULL REFERENCES integrations (id),
    destination          text        NOT NULL,
    -- When it is sent: the zone, the days between two, the time and the day.
    recurrence           jsonb       NOT NULL,
    -- The period of the next summary. It begins where the last one that was
    -- delivered ended, so nothing is left out when one is given up.
    period_start         timestamptz NOT NULL,
    period_end           timestamptz NOT NULL,
    -- When it is due: a minute after period_end, so that what happened in
    -- the period can be read, or later while it waits to be tried again.
    next_attempt_at      timestamptz NOT NULL,
    -- Set while a replica sends it; no other does until it has passed.
    claimed_until        timestamptz,
    -- The end of the period that was given up last, until something is sent
    -- again: a corrected channel gets it at once.
    given_up_end         timestamptz,
    attempts             integer     NOT NULL DEFAULT 0,
    last_sent_at         timestamptz,
    last_error           text,
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,

    CONSTRAINT alert_summaries_period_check CHECK (period_start < period_end)
);
CREATE UNIQUE INDEX alert_summaries_scope_key ON alert_summaries ((COALESCE(escalation_policy_id::text, '')));

-- +goose Down
DROP TABLE alert_summaries;
