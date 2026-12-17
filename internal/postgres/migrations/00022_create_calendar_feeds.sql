-- +goose Up
-- The calendar feeds that people subscribe to. A calendar has no session,
-- so a feed is reached by its token alone. The token is kept as it is and
-- not as a hash: its owner copies the address again for a second calendar,
-- and all that it opens is in the tables beside this one. See
-- docs/calendar-feeds.md.
CREATE TABLE calendar_feeds (
    token       text        PRIMARY KEY,
    user_id     uuid        NOT NULL REFERENCES users (id),
    -- The schedule that the feed shows. Null for the shifts of the person
    -- on every schedule.
    schedule_id uuid        REFERENCES schedules (id),
    created_at  timestamptz NOT NULL
);
-- A person has one address for each feed, so making a new one ends the old.
CREATE UNIQUE INDEX calendar_feeds_owner_key ON calendar_feeds (user_id, (COALESCE(schedule_id::text, '')));

-- +goose Down
DROP TABLE calendar_feeds;
