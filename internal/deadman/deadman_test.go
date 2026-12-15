package deadman_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/deadman"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/metrics/metricstest"
)

// token is the part of the address that must not be logged.
const token = "switch-token-marker-71e0"

// replica is a running switch whose health the test decides.
type replica struct {
	*deadman.Switch
	dbDown  atomic.Bool
	stalled atomic.Bool
	log     lockedBuffer
	reg     *prometheus.Registry
}

func (r *replica) Ping(context.Context) error {
	if r.dbDown.Load() {
		return errors.New("connection refused")
	}
	return nil
}

func (r *replica) Stalled() []string {
	if r.stalled.Load() {
		return []string{"escalation steps"}
	}
	return nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// run starts a replica that is configured by cfg.
func run(t *testing.T, cfg *config.DeadMansSwitch) *replica {
	t.Helper()
	r := &replica{}
	r.start(t, cfg)
	return r
}

func (r *replica) start(t *testing.T, cfg *config.DeadMansSwitch) {
	t.Helper()
	r.reg = prometheus.NewRegistry()
	r.Switch = deadman.New(slog.New(slog.NewTextHandler(&r.log, nil)), r, r)
	r.RegisterMetrics(r.reg)
	r.Configure(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.Run(ctx) })
	t.Cleanup(func() { cancel(); running.Wait() })
}

func (r *replica) count(t *testing.T, result string) float64 {
	t.Helper()
	return metricstest.Values(t, r.reg)[metrics.DeadMansSwitchPings+`{result="`+result+`"}`]
}

// service is an outside dead man's switch that counts the pings it gets.
type service struct {
	*httptest.Server
	pings  atomic.Int64
	status atomic.Int64
}

func newService(t *testing.T) *service {
	t.Helper()
	s := &service{}
	s.status.Store(http.StatusOK)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/"+token || !strings.HasPrefix(r.UserAgent(), "Beacon/") {
			t.Errorf("ping = %s %s by %q", r.Method, r.URL.Path, r.UserAgent())
		}
		s.pings.Add(1)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(int(s.status.Load()))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *service) config() *config.DeadMansSwitch {
	return &config.DeadMansSwitch{
		URL: config.NewSecret(config.SecretRef{Env: "URL"}, s.URL+"/"+token), Interval: config.Duration(5 * time.Millisecond),
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// more waits for pings that were sent after this call.
func (s *service) more(t *testing.T, what string) {
	t.Helper()
	from := s.pings.Load()
	eventually(t, what, func() bool { return s.pings.Load() >= from+3 })
}

// none checks that nothing more arrives once the replica has noticed.
func (s *service) none(t *testing.T, what string) {
	t.Helper()
	from := s.pings.Load()
	time.Sleep(100 * time.Millisecond)
	if n := s.pings.Load() - from; n != 0 {
		t.Errorf("%s: %d pings, want none", what, n)
	}
}

func TestPingsOnlyWhileHealthy(t *testing.T) {
	for _, tt := range []struct {
		name      string
		setBroken func(r *replica, broken bool)
		reason    string
	}{
		{"Postgres is down", func(r *replica, broken bool) { r.dbDown.Store(broken) }, "Postgres is not reachable"},
		{"a worker is stuck", func(r *replica, broken bool) { r.stalled.Store(broken) }, "no progress by: escalation steps"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newService(t)
			r := run(t, s.config())
			s.more(t, "pings of a healthy replica")

			tt.setBroken(r, true)
			eventually(t, "the log to say why", func() bool { return strings.Count(r.log.String(), tt.reason) == 1 })
			s.none(t, "while unhealthy")

			tt.setBroken(r, false)
			s.more(t, "pings after the recovery")
			if n := strings.Count(r.log.String(), tt.reason); n != 1 {
				t.Errorf("the reason was logged %d times, want once", n)
			}
			// A ping is counted after the service has answered it.
			eventually(t, "the successes to be counted", func() bool { return r.count(t, "success") >= 6 })
			if n := r.count(t, "failure"); n != 0 {
				t.Errorf("counted %v failures, want none", n)
			}
		})
	}
}

// TestAnyHealthyReplicaIsEnough: the replicas do not know of each other, so
// one that is broken takes nothing away from one that works.
func TestAnyHealthyReplicaIsEnough(t *testing.T) {
	s := newService(t)
	broken, healthy := run(t, s.config()), run(t, s.config())
	eventually(t, "both to ping", func() bool { return broken.count(t, "success") > 0 && healthy.count(t, "success") > 0 })
	broken.dbDown.Store(true)
	eventually(t, "the broken replica to fall silent", func() bool { return strings.Contains(broken.log.String(), "not healthy") })
	s.more(t, "pings of the healthy replica")
	healthy.dbDown.Store(true)
	eventually(t, "the last replica to fall silent", func() bool { return strings.Contains(healthy.log.String(), "not healthy") })
	s.none(t, "with no healthy replica")
}

// TestStartingIsNotAWarning: a replica that has just started has completed
// no pass yet, which is not worth a line in the log of every start.
func TestStartingIsNotAWarning(t *testing.T) {
	s := newService(t)
	r := &replica{}
	r.stalled.Store(true)
	r.start(t, s.config())
	s.none(t, "before the first passes")
	r.stalled.Store(false)
	s.more(t, "pings once started")
	if log := r.log.String(); log != "" {
		t.Errorf("log = %s, want nothing", log)
	}
}

func TestFailedPings(t *testing.T) {
	s := newService(t)
	s.status.Store(http.StatusFound)
	r := run(t, s.config())
	eventually(t, "failures", func() bool { return r.count(t, "failure") >= 3 })
	if r.count(t, "success") != 0 {
		t.Error("a redirect was counted as a success")
	}
	s.status.Store(http.StatusNoContent)
	eventually(t, "a success", func() bool { return r.count(t, "success") >= 1 })
	s.Close()
	eventually(t, "the log to say that nothing answers", func() bool { return strings.Count(r.log.String(), "level=ERROR") == 2 })
	log := r.log.String()
	if !strings.Contains(log, "answered HTTP status 302") || strings.Contains(log, token) || strings.Contains(log, s.URL) {
		t.Errorf("log = %s; want the status, and never the address", log)
	}
}

// TestAnAnswerCannotPutTheAddressInTheLog: the errors of net/http quote a
// Location that cannot be parsed, and this one repeats the address.
func TestAnAnswerCannotPutTheAddressInTheLog(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://"+r.Host+r.URL.Path+"%zz")
		w.WriteHeader(http.StatusFound)
	}))
	defer s.Close()
	r := run(t, &config.DeadMansSwitch{
		URL: config.NewSecret(config.SecretRef{Env: "URL"}, s.URL+"/"+token), Interval: config.Duration(5 * time.Millisecond),
	})
	eventually(t, "the failure in the log", func() bool { return strings.Contains(r.log.String(), "level=ERROR") })
	if log := r.log.String(); strings.Contains(log, token) || strings.Contains(log, s.URL) {
		t.Errorf("the log names the address: %s", log)
	}
}

func TestFollowsTheConfiguration(t *testing.T) {
	r := run(t, nil)
	if got := metricstest.Values(t, r.reg); len(got) != 0 {
		t.Errorf("without a switch there are series: %v", got)
	}
	s := newService(t)
	r.Configure(s.config())
	s.more(t, "pings once configured")
	other := newService(t)
	r.Configure(other.config())
	other.more(t, "pings of the new address")
	s.none(t, "the old address")
	r.Configure(nil)
	time.Sleep(50 * time.Millisecond)
	other.none(t, "without a switch")
}
