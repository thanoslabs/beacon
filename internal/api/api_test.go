package api_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thanoslabs/beacon/internal/api"
)

// TestInternalKeepsRealFailures: only the end of the request itself is
// answered StatusClientClosed and logged as information. A real failure is
// a 500 and an error in the log, even when the client has left meanwhile.
func TestInternalKeepsRealFailures(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tt := range []struct {
		name      string
		ctx       context.Context
		err       error
		code      int
		level     string
		wantError bool
	}{
		{"the client left", ended, fmt.Errorf("read: %w", context.Canceled), api.StatusClientClosed, "level=INFO", false},
		{"a failure after the client left", ended, errors.New("relation does not exist"), http.StatusInternalServerError, "level=ERROR", true},
		{"a cancellation while the client waits", context.Background(), context.Canceled, http.StatusInternalServerError, "level=ERROR", true},
		{"a failure", context.Background(), errors.New("boom"), http.StatusInternalServerError, "level=ERROR", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logged bytes.Buffer
			rec := httptest.NewRecorder()
			api.Internal(slog.New(slog.NewTextHandler(&logged, nil)), rec, httptest.NewRequestWithContext(tt.ctx, "GET", "/", nil), "list", tt.err)
			if rec.Code != tt.code {
				t.Errorf("answered %d, want %d", rec.Code, tt.code)
			}
			if !strings.Contains(logged.String(), tt.level) {
				t.Errorf("logged %q, want %s", logged.String(), tt.level)
			}
			if tt.wantError && !strings.Contains(logged.String(), tt.err.Error()) {
				t.Errorf("logged %q without the error", logged.String())
			}
		})
	}
}
