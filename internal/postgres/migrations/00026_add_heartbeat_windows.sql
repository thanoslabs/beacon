-- +goose Up
-- The interval and the grace that judge a heartbeat, as the configuration
-- that was applied last gives them. A check-in is measured by these, not by
-- the files of the replica that took it, so replicas that run different
-- files during a rollout agree on when a heartbeat is due. Null in a row
-- written before this migration until the configuration is applied, which
-- every start does before anything is judged. See docs/heartbeats.md.
ALTER TABLE heartbeats
    ADD COLUMN check_in_interval interval,
    ADD COLUMN grace             interval;

-- +goose Down
ALTER TABLE heartbeats
    DROP COLUMN check_in_interval,
    DROP COLUMN grace;
