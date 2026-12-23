package alert

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// This file finds alerts and notes by what a person types into the search
// of the web interface. Nothing here changes anything.

// LikePattern returns a pattern for ILIKE that matches text anywhere, with
// the characters that ILIKE gives a meaning taken as they are.
func LikePattern(text string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
	return "%" + escaped + "%"
}

// Search returns at most limit alerts that have text, in any case, in the
// name or the value of a label, in the value of an annotation, or in the
// name of their source; newest first, in the order of List. An alert's
// title is its alertname label, so a search for the title finds it.
//
// The scan follows the index of List and stops at limit matches, so a word
// that many alerts have is answered at once. A word that none has reads
// the whole table, which the caller bounds: it reads through q, a
// transaction with a statement timeout (postgres.ReadBounded).
func (s *Store) Search(ctx context.Context, q Querier, text string, limit int) ([]View, error) {
	rows, err := q.Query(ctx, `SELECT `+viewColumns+viewFrom+`
		WHERE s.name ILIKE $1
			OR EXISTS (SELECT 1 FROM jsonb_each_text(a.labels) l WHERE l.key ILIKE $1 OR l.value ILIKE $1)
			OR EXISTS (SELECT 1 FROM jsonb_each_text(a.annotations) n WHERE n.value ILIKE $1)
		ORDER BY a.started_at DESC, a.id DESC LIMIT $2`, LikePattern(text), limit)
	if err != nil {
		return nil, fmt.Errorf("search alerts: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanView)
	if err != nil {
		return nil, fmt.Errorf("search alerts: %w", err)
	}
	return out, nil
}

// NoteHit is a note that a search found, with what a person needs to open
// it: the alert whose page shows it.
type NoteHit struct {
	ID string
	// AlertID is the alert the note is about, or, for a note on a whole
	// group, the first alert of the group: both show the note.
	AlertID string
	// Alertname is the alertname label of that alert, or empty.
	Alertname  string
	Body       string
	AuthorName string
	CreatedAt  time.Time
}

// SearchNotes returns at most limit notes whose text has text in it, in
// any case, newest first. A deleted note is never found: what it said is
// kept only on the timeline, for whoever reads that alert's timeline. It
// reads through q, like Search.
func (s *Store) SearchNotes(ctx context.Context, q Querier, text string, limit int) ([]NoteHit, error) {
	rows, err := q.Query(ctx, `
		SELECT n.id::text, a.id::text, COALESCE(a.labels->>'alertname', ''), n.body, n.author_name, n.created_at
		FROM alert_notes n
		JOIN alerts a ON a.id = COALESCE(n.alert_id,
			(SELECT x.id FROM alerts x WHERE x.group_id = n.alert_group_id ORDER BY x.started_at, x.id LIMIT 1))
		WHERE n.deleted_at IS NULL AND n.body ILIKE $1
		ORDER BY n.created_at DESC, n.id DESC LIMIT $2`, LikePattern(text), limit)
	if err != nil {
		return nil, fmt.Errorf("search notes: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (NoteHit, error) {
		var h NoteHit
		err := row.Scan(&h.ID, &h.AlertID, &h.Alertname, &h.Body, &h.AuthorName, &h.CreatedAt)
		h.CreatedAt = h.CreatedAt.UTC()
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("search notes: %w", err)
	}
	return out, nil
}
