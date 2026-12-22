package deadman

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// StaleAfter is how long a replica may go without saying whether it is
	// healthy before what it said last no longer counts: it has stopped
	// without saying goodbye, or cannot reach Postgres. Such a replica gets
	// no traffic and claims no work, so it loses no alert, and it holds back
	// nobody's pings. It is several report intervals.
	StaleAfter = time.Minute
	// ForgetAfter is when the record of a replica that has said nothing for
	// that long is removed. It is only a cleanup.
	ForgetAfter = 3 * time.Minute
)

// Others is what this replica learns of the other replicas.
type Others struct {
	// Unhealthy says why one that reported recently is not healthy, or is
	// empty.
	Unhealthy string
	// Stale names the ones that have not reported for StaleAfter, which do
	// not count.
	Stale []string
}

// Peers is where the replicas of an install tell each other whether they are
// healthy, so that the switch reflects all of them: a replica pings only
// while no other one that runs is unhealthy.
type Peers interface {
	// Report records whether this replica is healthy, and returns what is
	// known of the others.
	Report(ctx context.Context, reason string) (Others, error)
	// Leave removes this replica's record, when it stops cleanly.
	Leave(ctx context.Context) error
}

// PeerStore keeps the health of the replicas in Postgres. It owns the
// replica_health table. Times are Postgres's, so that replicas whose clocks
// disagree still agree on which records are recent.
type PeerStore struct {
	db   *pgxpool.Pool
	name string
}

// NewPeerStore returns the record of the replica called name, which must
// differ between the processes that run at once.
func NewPeerStore(db *pgxpool.Pool, name string) *PeerStore {
	return &PeerStore{db: db, name: name}
}

// Report implements Peers.
func (p *PeerStore) Report(ctx context.Context, reason string) (Others, error) {
	var others Others
	_, err := p.db.Exec(ctx, `INSERT INTO replica_health (replica, healthy, reason, seen_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (replica) DO UPDATE SET healthy = EXCLUDED.healthy, reason = EXCLUDED.reason, seen_at = EXCLUDED.seen_at`,
		p.name, reason == "", reason)
	if err != nil {
		return others, fmt.Errorf("record the health of this replica: %w", err)
	}
	if _, err := p.db.Exec(ctx, `DELETE FROM replica_health WHERE seen_at < now() - $1::interval`, ForgetAfter); err != nil {
		return others, fmt.Errorf("forget replicas that are gone: %w", err)
	}
	rows, err := p.db.Query(ctx, `SELECT replica, healthy, reason, seen_at < now() - $2::interval FROM replica_health
		WHERE replica <> $1 AND (NOT healthy OR seen_at < now() - $2::interval) ORDER BY replica`, p.name, StaleAfter)
	if err != nil {
		return others, fmt.Errorf("read the health of the other replicas: %w", err)
	}
	type record struct {
		replica, reason string
		healthy, stale  bool
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var r record
		err := row.Scan(&r.replica, &r.healthy, &r.reason, &r.stale)
		return r, err
	})
	if err != nil {
		return others, fmt.Errorf("read the health of the other replicas: %w", err)
	}
	for _, r := range records {
		switch {
		case r.stale:
			others.Stale = append(others.Stale, r.replica)
		case others.Unhealthy == "":
			others.Unhealthy = fmt.Sprintf("replica %s is not healthy: %s", r.replica, r.reason)
		}
	}
	return others, nil
}

// Leave implements Peers.
func (p *PeerStore) Leave(ctx context.Context) error {
	if _, err := p.db.Exec(ctx, `DELETE FROM replica_health WHERE replica = $1`, p.name); err != nil {
		return fmt.Errorf("remove the health of this replica: %w", err)
	}
	return nil
}
