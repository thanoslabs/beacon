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

-- When some replica last looked for missed heartbeats, by its clock. Every
-- look moves it. A look that finds it older than heartbeat.WatchLapse knows
-- that Beacon as a whole stopped watching for that long, and gives the
-- heartbeats whose check-in was expected by then their interval and grace
-- again. The first look writes the row.
CREATE TABLE heartbeat_watch (
    only_row        boolean     PRIMARY KEY DEFAULT true CHECK (only_row),
    last_watched_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE heartbeat_watch;
DROP TABLE heartbeat_settings;
