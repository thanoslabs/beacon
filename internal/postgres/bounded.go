package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// cancelGrace is how much longer than the statement timeout the context of
// a bounded read lasts, so that Postgres cancels a slow statement itself
// and the connection goes back to the pool, rather than pgx dropping it.
const cancelGrace = 250 * time.Millisecond

// ReadBounded runs f in a read-only transaction whose statements Postgres
// cancels once they have run for d (SET LOCAL statement_timeout). A context
// deadline alone does not stop a query: pgx drops the connection, and the
// server goes on working until it next writes to it. f's context ends a
// little after d, in case the server cannot be reached.
//
// The read does not end when ctx is cancelled: a cancelled context makes pgx
// drop the connection in the middle of a statement, which costs the pool a
// connection and Postgres a backend that works on for nobody. The statement
// timeout bounds the work instead, and the caller that no longer wants the
// answer need not wait for it. Values of ctx, such as the request
// identifier, are kept.
//
// The error of a statement that ran out of time is reported by TimedOut.
func ReadBounded(ctx context.Context, db *pgxpool.Pool, d time.Duration, f func(ctx context.Context, tx pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d+cancelGrace)
	defer cancel()
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		ms := max(d.Milliseconds(), 1)
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, strconv.FormatInt(ms, 10)); err != nil {
			return err
		}
		return f(ctx, tx)
	})
}

// TimedOut reports whether err says that a statement was cancelled by its
// statement timeout, or that the context of a bounded read ran out.
func TimedOut(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" { // query_canceled
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
