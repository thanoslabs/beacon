package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Lock is an advisory lock that processes on every replica take turns for.
type Lock struct {
	// Key names the lock.
	Key string
	// Timeout bounds the wait for the lock. Zero waits as long as ctx lets.
	Timeout time.Duration
	// Waiting is called once, when the lock has not been granted after
	// Notice, so that the caller can say why it is slow.
	Notice  time.Duration
	Waiting func()
}

// keepAlive is how soon a connection that holds a lock is found to be dead,
// by Postgres when the holder is gone and by the holder when Postgres is:
// probes start after this much silence and come this often, and three that
// go unanswered end the connection.
const keepAlive = 15 * time.Second

// ErrLockLost is returned by WithLock when the connection that held the lock
// was gone by the time f returned: another process may have taken the lock
// while f ran.
var ErrLockLost = errors.New("the advisory lock was lost while it was held")

// WithLock runs f while this process holds the advisory lock l, so that
// every process that asks for the same key, on any replica, takes its turn.
// Unlike a lock in a transaction it is held across all the transactions
// that f makes. Waiters are granted the lock in the order they asked.
//
// The lock is held by a connection of its own, made beside the pool, so
// that f can use every connection of the pool however small it is. If that
// connection is lost the lock is let go with it; the connection uses TCP
// keepalives on both ends, so a holder that died or was cut off lets go in
// about a minute rather than when the operating system gives up. That holds
// for a direct connection: through a proxy, Postgres sees the proxy's
// connection, and lets go when the proxy notices that the holder is gone.
//
// When the wait exceeds l.Timeout, WithLock fails without calling f. When
// the lock was lost while f ran, it returns ErrLockLost, unless f failed.
//
// l.Key must differ from the key of any transaction-level lock that f
// takes, or f waits for itself.
func WithLock(ctx context.Context, db *pgxpool.Pool, l Lock, f func(ctx context.Context) error) (err error) {
	cfg := db.Config().ConnConfig.Copy()
	dialTimeout := cfg.ConnectTimeout
	if dialTimeout <= 0 {
		dialTimeout = 10 * time.Second
	}
	cfg.DialFunc = (&net.Dialer{
		Timeout:         dialTimeout,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: keepAlive, Interval: keepAlive, Count: 3},
	}).DialContext
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect for the lock %q: %w", l.Key, err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck // closing lets go of the lock in any case
	// The server probes the connection too, so that it lets go of the lock
	// of a holder that is gone. A session that holds a lock must not be
	// ended for being idle. Settings this server does not know, such as
	// idle_session_timeout before Postgres 14, are left alone.
	for _, set := range []string{
		fmt.Sprintf("SET tcp_keepalives_idle = %d", int(keepAlive.Seconds())),
		fmt.Sprintf("SET tcp_keepalives_interval = %d", int(keepAlive.Seconds())),
		"SET tcp_keepalives_count = 3",
		"SET idle_session_timeout = 0",
	} {
		if _, err := conn.Exec(ctx, set); err != nil && !unknownSetting(err) {
			return fmt.Errorf("prepare the connection for the lock %q: %w", l.Key, err)
		}
	}
	if l.Timeout > 0 {
		if _, err := conn.Exec(ctx, fmt.Sprintf("SET lock_timeout = %d", l.Timeout.Milliseconds())); err != nil {
			return fmt.Errorf("prepare the connection for the lock %q: %w", l.Key, err)
		}
	}
	stopNotice := func() bool { return false }
	if l.Waiting != nil && l.Notice > 0 {
		stopNotice = time.AfterFunc(l.Notice, l.Waiting).Stop
	}
	_, err = conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, l.Key)
	stopNotice()
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return fmt.Errorf("the lock %q was not granted within %s: another process holds it", l.Key, l.Timeout)
		}
		return fmt.Errorf("take the lock %q: %w", l.Key, err)
	}

	if err := f(ctx); err != nil {
		return err
	}
	var held bool
	if err := conn.QueryRow(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, l.Key).Scan(&held); err != nil || !held {
		return fmt.Errorf("%w: lock %q", ErrLockLost, l.Key)
	}
	return nil
}

// unknownSetting reports whether err says that the server does not know a
// setting.
func unknownSetting(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42704"
}
