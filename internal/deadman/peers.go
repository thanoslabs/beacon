package deadman

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// StaleAfter is how long a replica may go without saying whether it is
	// healthy before it counts as unhealthy: it has stopped without saying
	// goodbye, or cannot reach Postgres. It is several report intervals.
	StaleAfter = time.Minute
	// ForgetAfter is when a replica that has said nothing for that long is
	// forgotten, and no longer holds back the pings of the others.
	ForgetAfter = 10 * time.Minute
)

// Peers is where the replicas of an install tell each other whether they are
// healthy, so that the switch reflects all of them: a replica pings only
// while no other one that runs is unhealthy.
type Peers interface {
	// Report records whether this replica is healthy, and returns why
	// another one is not, or nothing.
	Report(ctx context.Context, reason string) (other string, err error)
	// Leave removes this replica's record, when it stops cleanly.
	Leave(ctx context.Context) error
}

// PeerStore keeps the health of the replicas in Postgres. It owns the
// replica_health table.
type PeerStore struct {
	db   *pgxpool.Pool
	name string
	now  func() time.Time
}

// NewPeerStore returns the record of the replica called name, which must
// stay the same across a restart of the process and differ between
// replicas.
func NewPeerStore(db *pgxpool.Pool, name string) *PeerStore {
	return &PeerStore{db: db, name: name, now: time.Now}
}

// SetClock replaces the clock, so tests can move time.
func (p *PeerStore) SetClock(now func() time.Time) { p.now = now }

// Report implements Peers.
func (p *PeerStore) Report(ctx context.Context, reason string) (string, error) {
	now := p.now()
	_, err := p.db.Exec(ctx, `INSERT INTO replica_health (replica, healthy, reason, seen_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (replica) DO UPDATE SET healthy = EXCLUDED.healthy, reason = EXCLUDED.reason, seen_at = EXCLUDED.seen_at`,
		p.name, reason == "", reason, now)
	if err != nil {
		return "", fmt.Errorf("record the health of this replica: %w", err)
	}
	if _, err := p.db.Exec(ctx, `DELETE FROM replica_health WHERE seen_at < $1`, now.Add(-ForgetAfter)); err != nil {
		return "", fmt.Errorf("forget replicas that are gone: %w", err)
	}
	var (
		other, why string
		seen       time.Time
	)
	err = p.db.QueryRow(ctx, `SELECT replica, reason, seen_at FROM replica_health
		WHERE replica <> $1 AND (NOT healthy OR seen_at < $2) ORDER BY replica LIMIT 1`, p.name, now.Add(-StaleAfter)).Scan(&other, &why, &seen)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the health of the other replicas: %w", err)
	case seen.Before(now.Add(-StaleAfter)):
		return fmt.Sprintf("replica %s has not said for %s whether it is healthy", other, now.Sub(seen).Round(time.Second)), nil
	default:
		return fmt.Sprintf("replica %s is not healthy: %s", other, why), nil
	}
}

// Leave implements Peers.
func (p *PeerStore) Leave(ctx context.Context) error {
	if _, err := p.db.Exec(ctx, `DELETE FROM replica_health WHERE replica = $1`, p.name); err != nil {
		return fmt.Errorf("remove the health of this replica: %w", err)
	}
	return nil
}
