package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WithLock runs f while this process holds the advisory lock named key, so
// that every process that asks for the same key, on any replica, takes its
// turn. Unlike a lock in a transaction it is held across all the
// transactions that f makes.
//
// The lock is held by a connection of its own, made beside the pool, so
// that f can use every connection of the pool however small it is. If that
// connection is lost the lock is let go with it.
//
// key must differ from the key of any transaction-level lock that f takes,
// or f waits for itself.
func WithLock(ctx context.Context, db *pgxpool.Pool, key string, f func(ctx context.Context) error) error {
	conn, err := pgx.ConnectConfig(ctx, db.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connect for the lock %q: %w", key, err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck // closing lets go of the lock in any case
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("take the lock %q: %w", key, err)
	}
	return f(ctx)
}
