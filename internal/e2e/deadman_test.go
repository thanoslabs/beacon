package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDeadMansSwitch gives the running process a dead man's switch with a
// reload: it is pinged because the real workers get on with their work, and
// the address, which is a secret, is in no log.
func TestDeadMansSwitch(t *testing.T) {
	pings := make(chan struct{}, 100)
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { pings <- struct{}{} }))
	defer s.Close()
	b := start(t)
	if err := os.WriteFile(filepath.Join(b.dir, "switch-url"), []byte(s.URL+"/switch-token-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.reload(configuration+"dead_mans_switch: {url: {file: switch-url}, interval: 10s}\n", 1)
	select {
	case <-pings:
	case <-time.After(30 * time.Second):
		t.Fatalf("no ping:\n%s", b.output())
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(b.metrics("beacon_dead_mans_switch_pings_total"), `{result="success"} 1`); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("metrics = %s", b.metrics("beacon_dead_mans_switch"))
		}
	}
	if strings.Contains(b.output(), "switch-token-marker") {
		t.Error("the log holds the address of the switch")
	}
}
