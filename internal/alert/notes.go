package alert

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/postgres"
)

// MaxNoteLength bounds the text of a note, in characters. A note is a line
// or a paragraph of context for whoever is on call, not a document.
const MaxNoteLength = 2000

// The timeline events of notes. Their data holds the note's identifier
// (note_id). An edit and a delete also keep the text the note had before
// (was), so the timeline shows what was changed and by whom; a purge blanks
// that text everywhere and records who purged it.
const (
	EventNoteAdded   EventType = "note_added"
	EventNoteEdited  EventType = "note_edited"
	EventNoteDeleted EventType = "note_deleted"
	EventNotePurged  EventType = "note_purged"
)

// ErrNoteBody is returned for a note whose text is empty or too long.
var ErrNoteBody = fmt.Errorf("a note is 1 to %d characters", MaxNoteLength)

// ErrNotAuthor is returned when somebody other than its author edits a
// note, or deletes one without the right to delete any.
var ErrNotAuthor = errors.New("only the author of a note may edit it, and only the author or an admin delete it")

// ErrNoteAuthor is returned for a note whose author is neither a Beacon user
// nor an API token: a note can only be changed by whoever wrote it, so
// whoever wrote it must be known.
var ErrNoteAuthor = errors.New("a note is written by a Beacon user or an API token")

// Note is a note on an alert, or on a whole group.
type Note struct {
	ID      string
	GroupID string
	// AlertID is empty for a note on the whole group.
	AlertID string
	Body    string
	// Author is whoever wrote the note. Its Name is the name it had then.
	Author    Actor
	CreatedAt time.Time
	// EditedAt is when the text was last changed, or nil.
	EditedAt *time.Time
}

// NewNote is a note to add. Exactly one of GroupID and AlertID is set.
type NewNote struct {
	GroupID string
	AlertID string
	Body    string
	Author  Actor
}

const noteColumns = `n.id::text, n.alert_group_id::text, coalesce(n.alert_id::text, ''), n.body, n.author_type, n.author_id::text,
	n.author_name, coalesce(n.author_provider, ''), n.created_at, n.edited_at`

func scanNote(row pgx.CollectableRow) (Note, error) {
	var n Note
	err := row.Scan(&n.ID, &n.GroupID, &n.AlertID, &n.Body, &n.Author.Type, &n.Author.ID, &n.Author.Name, &n.Author.Provider, &n.CreatedAt, &n.EditedAt)
	return n, err
}

// noteBody checks the text of a note and returns it without the space
// around it.
func noteBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > MaxNoteLength || !utf8.ValidString(body) {
		return "", ErrNoteBody
	}
	return body, nil
}

func noteAuthor(a Actor) error {
	if (a.Type != ActorUser && a.Type != ActorAPIToken) || a.ID == "" {
		return ErrNoteAuthor
	}
	return nil
}

// AddNote adds a note to an alert or to a group, and records it on the
// timeline. A note may be added whatever the state of the alerts, resolved
// included: what was found is often written down afterwards.
func (s *Store) AddNote(ctx context.Context, n NewNote) (note Note, err error) {
	body, err := noteBody(n.Body)
	if err != nil {
		return Note{}, err
	}
	if err := noteAuthor(n.Author); err != nil {
		return Note{}, err
	}
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		var a Alert
		if n.AlertID != "" {
			err := tx.QueryRow(ctx, `SELECT id::text, group_id::text FROM alerts WHERE id = $1`, n.AlertID).Scan(&a.ID, &a.GroupID)
			if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
				return ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("read alert: %w", err)
			}
		} else {
			err := tx.QueryRow(ctx, `SELECT id::text FROM alert_groups WHERE id = $1`, n.GroupID).Scan(&a.GroupID)
			if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
				return ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("read alert group: %w", err)
			}
		}
		now := s.now()
		rows, err := tx.Query(ctx, `INSERT INTO alert_notes AS n (alert_group_id, alert_id, body, author_type, author_id, author_name, author_provider, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+noteColumns,
			a.GroupID, nullable(a.ID), body, n.Author.Type, n.Author.ID, n.Author.Name, nullable(n.Author.Provider), now)
		if err != nil {
			return fmt.Errorf("add note: %w", err)
		}
		note, err = pgx.CollectExactlyOneRow(rows, scanNote)
		if err != nil {
			return fmt.Errorf("add note: %w", err)
		}
		return s.recordNote(ctx, tx, note, a, EventNoteAdded, n.Author, now, "")
	})
	return note, err
}

// EditNote replaces the text of a note. Only its author may. The timeline
// keeps the text it replaces.
func (s *Store) EditNote(ctx context.Context, noteID, body string, by Actor) (note Note, err error) {
	body, err = noteBody(body)
	if err != nil {
		return Note{}, err
	}
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		old, err := lockNote(ctx, tx, noteID, by, false)
		if err != nil {
			return err
		}
		now := s.now()
		rows, err := tx.Query(ctx, `UPDATE alert_notes AS n SET body = $2, edited_at = $3 WHERE id = $1 RETURNING `+noteColumns, noteID, body, now)
		if err != nil {
			return fmt.Errorf("edit note: %w", err)
		}
		note, err = pgx.CollectExactlyOneRow(rows, scanNote)
		if err != nil {
			return fmt.Errorf("edit note: %w", err)
		}
		return s.recordNote(ctx, tx, note, Alert{ID: old.AlertID, GroupID: old.GroupID}, EventNoteEdited, by, now, old.Body)
	})
	return note, err
}

// DeleteNote deletes a note: its author may, and so may anybody when
// anyAuthor is set, which the caller decides from the role. The note leaves
// the alert; the timeline keeps its last text, until it is purged.
func (s *Store) DeleteNote(ctx context.Context, noteID string, by Actor, anyAuthor bool) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		old, err := lockNote(ctx, tx, noteID, by, anyAuthor)
		if err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `UPDATE alert_notes SET body = '', deleted_at = $2 WHERE id = $1`, noteID, now); err != nil {
			return fmt.Errorf("delete note: %w", err)
		}
		return s.recordNote(ctx, tx, old, Alert{ID: old.AlertID, GroupID: old.GroupID}, EventNoteDeleted, by, now, old.Body)
	})
}

// PurgeNote erases a note and every earlier text of it that the timeline
// kept, for a secret that was pasted or for abuse, and records who purged
// it. It is for admins, which the caller checks. A note that was deleted can
// still be purged; one that was purged is ErrNotFound.
func (s *Store) PurgeNote(ctx context.Context, noteID string, by Actor) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+noteColumns+` FROM alert_notes n WHERE n.id = $1 AND n.purged_at IS NULL FOR UPDATE`, noteID)
		if err != nil {
			return fmt.Errorf("read note: %w", err)
		}
		old, err := pgx.CollectExactlyOneRow(rows, scanNote)
		if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read note: %w", err)
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `UPDATE alert_notes SET body = '', deleted_at = coalesce(deleted_at, $2), purged_at = $2 WHERE id = $1`, noteID, now); err != nil {
			return fmt.Errorf("purge note: %w", err)
		}
		// The earlier texts are in the events of the note's group.
		if _, err := tx.Exec(ctx, `UPDATE alert_events SET data = (data - 'was') || '{"purged": true}'::jsonb
			WHERE alert_group_id = $1 AND type = ANY($2) AND data->>'note_id' = $3`,
			old.GroupID, []string{string(EventNoteEdited), string(EventNoteDeleted)}, noteID); err != nil {
			return fmt.Errorf("purge the note's earlier texts: %w", err)
		}
		return s.recordNote(ctx, tx, old, Alert{ID: old.AlertID, GroupID: old.GroupID}, EventNotePurged, by, now, "")
	})
}

// lockNote locks a note that has not been deleted, and checks that by wrote
// it, unless anyAuthor is set.
func lockNote(ctx context.Context, tx pgx.Tx, noteID string, by Actor, anyAuthor bool) (Note, error) {
	rows, err := tx.Query(ctx, `SELECT `+noteColumns+` FROM alert_notes n WHERE n.id = $1 AND n.deleted_at IS NULL FOR UPDATE`, noteID)
	if err != nil {
		return Note{}, fmt.Errorf("read note: %w", err)
	}
	n, err := pgx.CollectExactlyOneRow(rows, scanNote)
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, fmt.Errorf("read note: %w", err)
	}
	if !n.WrittenBy(by) && !anyAuthor {
		return Note{}, ErrNotAuthor
	}
	return n, nil
}

// WrittenBy reports whether a is the author of the note: the same user or
// the same API token, from wherever they act.
func (n Note) WrittenBy(a Actor) bool {
	return a.ID != "" && a.Type == n.Author.Type && a.ID == n.Author.ID
}

// recordNote writes the timeline event of a note and tells the observers. a
// names the note's alert, or only its group; was is the text the change
// replaced, or empty.
func (s *Store) recordNote(ctx context.Context, tx pgx.Tx, n Note, a Alert, typ EventType, by Actor, at time.Time, was string) error {
	data := map[string]any{"note_id": n.ID}
	if was != "" {
		data["was"] = was
	}
	ev := Event{AlertID: n.AlertID, GroupID: n.GroupID, Type: typ, Actor: by, OccurredAt: at, Data: data}
	if err := AppendEvent(ctx, tx, &ev); err != nil {
		return err
	}
	for _, o := range s.observers {
		if err := o(ctx, tx, ev, a); err != nil {
			return fmt.Errorf("after %s event: %w", typ, err)
		}
	}
	return nil
}

// Note returns a note that has not been deleted.
func (s *Store) Note(ctx context.Context, noteID string) (Note, error) {
	rows, err := s.db.Query(ctx, `SELECT `+noteColumns+` FROM alert_notes n WHERE n.id = $1 AND n.deleted_at IS NULL`, noteID)
	if err != nil {
		return Note{}, fmt.Errorf("read note: %w", err)
	}
	n, err := pgx.CollectExactlyOneRow(rows, scanNote)
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, fmt.Errorf("read note: %w", err)
	}
	return n, nil
}

// Querier is what reading notes needs: a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// GroupNotes returns the notes of a group that have not been deleted, on the
// group and on each of its alerts, oldest first.
func GroupNotes(ctx context.Context, q Querier, groupID string) ([]Note, error) {
	return queryNotes(ctx, q, `SELECT `+noteColumns+` FROM alert_notes n
		WHERE n.alert_group_id = $1 AND n.deleted_at IS NULL ORDER BY n.created_at, n.id`, groupID)
}

// GroupNotes returns the notes of a group, or ErrNotFound when there is no
// such group.
func (s *Store) GroupNotes(ctx context.Context, groupID string) ([]Note, error) {
	var exists bool
	err := s.db.QueryRow(ctx, `SELECT true FROM alert_groups WHERE id = $1`, groupID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read alert group: %w", err)
	}
	return GroupNotes(ctx, s.db, groupID)
}

// AlertNotes returns the notes that concern an alert: its own and those on
// its whole group, oldest first, or ErrNotFound when there is no such alert.
// They are the notes whose events its timeline shows.
func (s *Store) AlertNotes(ctx context.Context, alertID string) ([]Note, error) {
	var groupID string
	err := s.db.QueryRow(ctx, `SELECT group_id::text FROM alerts WHERE id = $1`, alertID).Scan(&groupID)
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read alert: %w", err)
	}
	return queryNotes(ctx, s.db, `SELECT `+noteColumns+` FROM alert_notes n
		WHERE n.alert_group_id = $2 AND (n.alert_id = $1 OR n.alert_id IS NULL) AND n.deleted_at IS NULL
		ORDER BY n.created_at, n.id`, alertID, groupID)
}

// LatestNotes returns, for each of the alerts, the newest note on it or on
// its group, for a summary.
func LatestNotes(ctx context.Context, q Querier, alertIDs []string) (map[string]Note, error) {
	if alertIDs == nil {
		alertIDs = []string{}
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (a.id) a.id::text, `+noteColumns+`
		FROM alerts a JOIN alert_notes n ON n.alert_group_id = a.group_id AND (n.alert_id = a.id OR n.alert_id IS NULL)
		WHERE a.id = ANY($1) AND n.deleted_at IS NULL
		ORDER BY a.id, n.created_at DESC, n.id DESC`, alertIDs)
	if err != nil {
		return nil, fmt.Errorf("read notes: %w", err)
	}
	out := map[string]Note{}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var id string
		var n Note
		err := row.Scan(&id, &n.ID, &n.GroupID, &n.AlertID, &n.Body, &n.Author.Type, &n.Author.ID, &n.Author.Name, &n.Author.Provider, &n.CreatedAt, &n.EditedAt)
		out[id] = n
		return struct{}{}, err
	})
	if err != nil {
		return nil, fmt.Errorf("read notes: %w", err)
	}
	return out, nil
}

// queryNotes runs a query that selects noteColumns.
func queryNotes(ctx context.Context, q Querier, sql string, args ...any) ([]Note, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read notes: %w", err)
	}
	notes, err := pgx.CollectRows(rows, scanNote)
	if err != nil {
		return nil, fmt.Errorf("read notes: %w", err)
	}
	return notes, nil
}
