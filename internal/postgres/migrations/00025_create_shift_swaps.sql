-- +goose Up
-- Shift swaps: somebody offers time on which they are on call, and another
-- member of the rotation takes it, perhaps for time of their own. An
-- accepted swap is carried out by overrides, one for each side, which name
-- it. Rows are never deleted: they are the record of who offered, accepted
-- and cancelled. See docs/shift-swaps.md.
CREATE TABLE shift_swaps (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    schedule_id      uuid        NOT NULL REFERENCES schedules (id),
    offered_by       uuid        NOT NULL REFERENCES users (id),
    -- The one person who may accept. Null means any member of the rotation.
    offered_to       uuid        REFERENCES users (id),
    starts_at        timestamptz NOT NULL,
    ends_at          timestamptz NOT NULL,
    -- The dates between which whoever offers takes time in return. Null
    -- means that they take none.
    return_from      timestamptz,
    return_until     timestamptz,
    reason           text        NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL,

    accepted_by      uuid        REFERENCES users (id),
    accepted_at      timestamptz,
    return_starts_at timestamptz,
    return_ends_at   timestamptz,

    -- cancelled_at without a person means that the configuration ended it:
    -- the schedule was removed before the swap began.
    cancelled_by     uuid        REFERENCES users (id),
    cancelled_at     timestamptz,

    CONSTRAINT shift_swaps_period_check CHECK (ends_at > starts_at),
    CONSTRAINT shift_swaps_people_check CHECK (offered_to <> offered_by AND accepted_by <> offered_by),
    CONSTRAINT shift_swaps_accepted_check CHECK ((accepted_by IS NULL) = (accepted_at IS NULL)),
    CONSTRAINT shift_swaps_return_check CHECK (
        (return_starts_at IS NULL) = (return_ends_at IS NULL)
        AND (return_from IS NULL) = (return_until IS NULL)
        AND return_until > return_from
        -- Nobody gets time in return that they did not agree to.
        AND (return_starts_at IS NULL OR (accepted_by IS NOT NULL AND return_from IS NOT NULL
            AND return_ends_at > return_starts_at AND return_starts_at >= return_from AND return_ends_at <= return_until))),
    CONSTRAINT shift_swaps_cancelled_check CHECK (cancelled_by IS NULL OR cancelled_at IS NOT NULL)
);
CREATE INDEX shift_swaps_schedule_idx ON shift_swaps (schedule_id, starts_at) WHERE cancelled_at IS NULL;

-- The overrides of a swap. A replica of the previous release reads them as
-- the overrides they are.
ALTER TABLE schedule_overrides ADD COLUMN swap_id uuid REFERENCES shift_swaps (id);
CREATE INDEX schedule_overrides_swap_idx ON schedule_overrides (swap_id) WHERE swap_id IS NOT NULL;

-- +goose Down
DROP INDEX schedule_overrides_swap_idx;
ALTER TABLE schedule_overrides DROP COLUMN swap_id;
DROP TABLE shift_swaps;
