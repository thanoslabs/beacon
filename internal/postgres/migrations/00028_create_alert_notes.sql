-- +goose Up
-- Notes that people write on an alert or on a whole group. A note is runtime
-- state, written through the API or from chat. The timeline records each
-- change with the note's identifier, and an edit or a delete with the text it
-- replaced; a purge blanks the note and those texts.
CREATE TABLE alert_notes (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    alert_group_id    uuid        NOT NULL REFERENCES alert_groups (id),
    -- Null for a note on the whole group.
    alert_id          uuid        REFERENCES alerts (id),
    body              text        NOT NULL,
    -- The author: a user or an API token, as on alert_events. Only the
    -- author may edit or delete the note.
    author_type       text        NOT NULL,
    author_id         uuid        NOT NULL,
    author_name       text        NOT NULL DEFAULT '',
    -- Set when the note was written from a chat service.
    author_provider   text,
    created_at        timestamptz NOT NULL,
    edited_at         timestamptz,
    deleted_at        timestamptz,
    -- Set when an admin purged the note: its text and its earlier texts on
    -- the timeline are blank.
    purged_at         timestamptz,

    CONSTRAINT alert_notes_author_type_check CHECK (author_type IN ('user', 'api_token')),
    CONSTRAINT alert_notes_body_check CHECK (char_length(body) BETWEEN 1 AND 2000 OR (deleted_at IS NOT NULL AND body = '')),
    CONSTRAINT alert_notes_purged_check CHECK (purged_at IS NULL OR deleted_at IS NOT NULL)
);

CREATE INDEX alert_notes_group_idx ON alert_notes (alert_group_id, created_at) WHERE deleted_at IS NULL;

-- +goose Down
DROP TABLE alert_notes;
