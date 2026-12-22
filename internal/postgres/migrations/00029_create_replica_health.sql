-- +goose Up
-- Whether each replica that pings the dead man's switch is healthy, as it
-- last said. A replica pings only while every other replica that has said
-- so recently is healthy too, and one that has not said so for a while
-- counts as unhealthy until it is forgotten. A replica that stops cleanly
-- removes its row. See docs/dead-mans-switch.md.
CREATE TABLE replica_health (
    -- The host name and the listen address, which a replica keeps across
    -- a restart of its process.
    replica  text        PRIMARY KEY,
    healthy  boolean     NOT NULL,
    -- Why it is not healthy, in Beacon's words; empty when it is.
    reason   text        NOT NULL DEFAULT '',
    seen_at  timestamptz NOT NULL
);

-- +goose Down
DROP TABLE replica_health;
