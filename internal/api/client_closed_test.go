package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request the client abandoned fails with context.Canceled. writeError
// answers 500, but nobody reads it: the log and the metrics record 499, the
// client's doing, instead of a server fault.
func TestLoggingRecordsAbandonedRequestAs499(t *testing.T) {
	cases := []struct {
		name       string
		cancel     bool
		write      func(s *Server, w http.ResponseWriter, r *http.Request)
		wantStatus string
	}{
		{
			name:   "cancelled request that failed",
			cancel: true,
			write: func(s *Server, w http.ResponseWriter, r *http.Request) {
				s.writeError(w, r.Context().Err())
			},
			wantStatus: "499",
		},
		{
			name:   "live request that failed stays a server error",
			cancel: false,
			write: func(s *Server, w http.ResponseWriter, _ *http.Request) {
				s.writeError(w, context.Canceled)
			},
			wantStatus: "500",
		},
		{
			name:   "cancelled request that succeeded keeps its status",
			cancel: true,
			write: func(s *Server, w http.ResponseWriter, _ *http.Request) {
				s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			},
			wantStatus: "200",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))}
			h := s.logging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.write(s, w, r)
			}))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil).WithContext(ctx)
			h.ServeHTTP(httptest.NewRecorder(), req)

			if want := "status=" + tc.wantStatus + " "; !strings.Contains(logs.String(), want) {
				t.Fatalf("log = %q, want %q", logs.String(), want)
			}
			got := s.counters.snapshot()
			if len(got) != 1 || got[0].method != http.MethodGet || got[0].status != tc.wantStatus || got[0].count != 1 {
				t.Fatalf("counters = %+v, want GET %s once", got, tc.wantStatus)
			}
		})
	}
}
