-- +goose Up
-- The re-page policy (docs/escalation.md): a policy may page a group again
-- when it is still not resolved a stated time after its escalation stopped.
-- That time is the same timer as the next step's, next_step_at, which is now
-- also set on an escalation that is acknowledged or exhausted when a re-page
-- is due. Workers take every due row, whatever its status, with SKIP LOCKED.
ALTER TABLE escalations DROP CONSTRAINT escalations_timer_check;
ALTER TABLE escalations ADD CONSTRAINT escalations_timer_check
    CHECK ((status <> 'active' OR next_step_at IS NOT NULL) AND (status <> 'resolved' OR next_step_at IS NULL));

-- How many times the group has been paged again.
ALTER TABLE escalations ADD COLUMN repages integer NOT NULL DEFAULT 0;
ALTER TABLE escalations ADD CONSTRAINT escalations_repages_check CHECK (repages >= 0);

DROP INDEX escalations_due_idx;
CREATE INDEX escalations_due_idx ON escalations (next_step_at) WHERE next_step_at IS NOT NULL;

-- +goose Down
DROP INDEX escalations_due_idx;
CREATE INDEX escalations_due_idx ON escalations (next_step_at) WHERE status = 'active';
ALTER TABLE escalations DROP CONSTRAINT escalations_repages_check;
ALTER TABLE escalations DROP COLUMN repages;
UPDATE escalations SET next_step_at = NULL WHERE status <> 'active';
ALTER TABLE escalations DROP CONSTRAINT escalations_timer_check;
ALTER TABLE escalations ADD CONSTRAINT escalations_timer_check CHECK ((status = 'active') = (next_step_at IS NOT NULL));
