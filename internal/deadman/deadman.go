// Package deadman pings an external dead man's switch while this replica is
// healthy, so that an outside service tells someone when Beacon cannot.
// docs/dead-mans-switch.md is the guide.
package deadman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/outbound"
	"github.com/thanoslabs/beacon/internal/version"
)

const (
	// recheckAfter is how soon an unhealthy replica looks again, so that
	// the pings resume soon after it has recovered.
	recheckAfter = 5 * time.Second
	// retryAfter is how soon a ping that failed is sent again, when the
	// interval is longer: one lost request should not page anyone.
	retryAfter = 30 * time.Second
	// startingFor is how long a replica that has not been healthy yet is
	// taken to be starting, which is not worth a warning.
	startingFor = 30 * time.Second
	// databaseTimeout bounds the question to Postgres.
	databaseTimeout = 5 * time.Second
)

// Values of the result label.
const (
	resultSuccess = "success"
	resultFailure = "failure"
)

// Database is what is asked whether Postgres is reachable.
type Database interface {
	Ping(ctx context.Context) error
}

// Workers is what is asked whether the background work gets on.
type Workers interface {
	// Stalled names the workers that have stopped completing their work.
	Stalled() []string
}

// Switch pings. Every healthy replica pings on its own: a ping says that
// somebody is there, so more of them do no harm, and none has to know
// whether another is running.
type Switch struct {
	logger  *slog.Logger
	db      Database
	workers Workers
	http    *http.Client
	pings   *prometheus.CounterVec

	// active follows the configuration. It is nil when no switch is
	// configured.
	active atomic.Pointer[config.DeadMansSwitch]
	// changed wakes Run when active was replaced.
	changed chan struct{}
	// warnFrom is when being unhealthy is worth a warning: at once, for a
	// replica that has been healthy.
	warnFrom time.Time
	// silent is whether the log already says that pings are withheld, and
	// failing whether it says that they fail. Only Run's goroutine uses
	// these and warnFrom.
	silent, failing bool
}

// New returns a switch that pings nothing until Configure is called.
func New(logger *slog.Logger, db Database, workers Workers) *Switch {
	return &Switch{
		logger: logger, db: db, workers: workers, http: outbound.NewClient(),
		pings: metrics.NewCounterVec(metrics.DeadMansSwitchPings), changed: make(chan struct{}, 1),
	}
}

// RegisterMetrics registers the metrics of the switch on reg.
func (s *Switch) RegisterMetrics(reg prometheus.Registerer) { reg.MustRegister(s.pings) }

// Configure sets what is pinged from now on. Nil means nothing is.
func (s *Switch) Configure(cfg *config.DeadMansSwitch) {
	if cfg != nil {
		s.pings.WithLabelValues(resultSuccess)
		s.pings.WithLabelValues(resultFailure)
	}
	s.active.Store(cfg)
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// Run pings until ctx is cancelled: at once when this replica is healthy,
// and then every interval.
func (s *Switch) Run(ctx context.Context) {
	s.warnFrom = time.Now().Add(startingFor)
	for {
		// What was configured until now is what is about to be read.
		select {
		case <-s.changed:
		default:
		}
		// A nil channel is never ready: without a switch there is nothing
		// to do until the configuration changes.
		var next <-chan time.Time
		if cfg := s.active.Load(); cfg != nil {
			next = time.After(s.beat(ctx, cfg))
		}
		select {
		case <-ctx.Done():
			return
		case <-next:
		case <-s.changed:
		}
	}
}

// beat pings once if this replica is healthy, and returns when to do it
// again.
func (s *Switch) beat(ctx context.Context, cfg *config.DeadMansSwitch) time.Duration {
	interval := time.Duration(cfg.Interval)
	if reason := s.unhealthy(ctx); reason != "" {
		if !s.silent && ctx.Err() == nil && !time.Now().Before(s.warnFrom) {
			s.logger.WarnContext(ctx, "not pinging the dead man's switch: this replica is not healthy", slog.String("reason", reason))
			s.silent = true
		}
		return min(interval, recheckAfter)
	}
	s.warnFrom = time.Time{}
	if s.silent {
		s.logger.InfoContext(ctx, "pinging the dead man's switch again: this replica is healthy")
		s.silent = false
	}
	if err := s.ping(ctx, cfg.URL.Reveal()); err != nil {
		if ctx.Err() != nil {
			// Beacon is stopping, which says nothing about the switch.
			return interval
		}
		s.pings.WithLabelValues(resultFailure).Inc()
		if !s.failing {
			s.logger.ErrorContext(ctx, "ping the dead man's switch", slog.Any("error", err))
			s.failing = true
		}
		return min(interval, retryAfter)
	}
	s.pings.WithLabelValues(resultSuccess).Inc()
	if s.failing {
		s.logger.InfoContext(ctx, "the dead man's switch takes pings again")
		s.failing = false
	}
	return interval
}

// unhealthy says why this replica must not ping, or nothing.
func (s *Switch) unhealthy(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		// The error can name the database's user and host, which the log of
		// the workers does too. It is left out here all the same.
		return "Postgres is not reachable"
	}
	if stalled := s.workers.Stalled(); len(stalled) > 0 {
		return "no progress by: " + strings.Join(stalled, ", ")
	}
	return ""
}

// ping makes one request. Its errors never name the address, which is the
// secret that lets anyone keep the switch quiet.
func (s *Switch) ping(ctx context.Context, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("the address in the configuration is not one a request can be made to")
	}
	req.Header.Set("User-Agent", "Beacon/"+version.Version)
	resp, err := s.http.Do(req)
	if err != nil {
		return outbound.Cause(err)
	}
	defer resp.Body.Close() //nolint:errcheck // nothing to do if closing a read body fails
	outbound.Discard(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("the dead man's switch answered HTTP status %d", resp.StatusCode)
	}
	return nil
}
