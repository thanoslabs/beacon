-- +goose Up
-- The interval and the grace of every heartbeat source, as the configuration
-- that was applied last gives them. Every check-in is measured by these,
-- whichever replica takes it and whatever files that replica runs, and a
-- check-in for a source that is not here is not recorded: the configuration
-- applied last does not have it as a heartbeat. See docs/heartbeats.md.
CREATE TABLE heartbeat_settings (
    source_id         uuid     PRIMARY KEY REFERENCES sources (id),
    check_in_interval interval NOT NULL,
    grace             interval NOT NULL
);

-- Filled from the sources as they were provisioned last, so that a check-in
-- taken before the configuration is applied again is recorded. The
-- durations are written as in the files ("1w2d3h"), which Postgres reads
-- once each unit is followed by a space. They are stored as seconds, as
-- Beacon writes them: an interval of days would be a calendar day, which is
-- an hour off across a change of clocks when the session's zone has one.
INSERT INTO heartbeat_settings (source_id, check_in_interval, grace)
SELECT id,
    make_interval(secs => EXTRACT(EPOCH FROM regexp_replace(spec->'heartbeat'->>'interval', '([a-z]+)', '\1 ', 'g')::interval)),
    make_interval(secs => EXTRACT(EPOCH FROM regexp_replace(COALESCE(spec->'heartbeat'->>'grace', '0s'), '([a-z]+)', '\1 ', 'g')::interval))
FROM sources
WHERE removed_at IS NULL AND spec->>'type' = 'heartbeat' AND spec->'heartbeat'->>'interval' IS NOT NULL;

-- When some replica last looked for missed heartbeats, by Postgres's clock,
-- so that replicas whose clocks disagree agree on it. Every look moves it. A
-- look that finds it older than heartbeat.WatchLapse knows that Beacon as a
-- whole stopped watching for that long, and gives the heartbeats whose
-- check-in was expected by then their interval and grace again.
--
-- It is written now, so that the downtime of this upgrade counts. An install
-- with no heartbeat sources does not look, so when it gets one, its first
-- look sees a lapse; that is harmless, because no heartbeat of it has
-- checked in yet.
CREATE TABLE heartbeat_watch (
    only_row        boolean     PRIMARY KEY DEFAULT true CHECK (only_row),
    last_watched_at timestamptz NOT NULL
);

INSERT INTO heartbeat_watch (last_watched_at) VALUES (now());

-- +goose Down
DROP TABLE heartbeat_watch;
DROP TABLE heartbeat_settings;
