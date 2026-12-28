package api

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/herdr"
)

func TestHerdrErrorStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantCode   string
		wantStatus int
	}{
		{
			name:       "closed client maps to unavailable",
			err:        fmt.Errorf("agent.get: %w", herdr.ErrClosed),
			wantCode:   "herdr_unavailable",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "dial failure maps to unavailable",
			err:        fmt.Errorf("herdr: dial /tmp/x.sock: %w", &net.OpError{Op: "dial", Net: "unix", Err: errors.New("connection refused")}),
			wantCode:   "herdr_unavailable",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "connection lost maps to unavailable",
			err:        fmt.Errorf("herdr: connection closed by peer: %w", io.EOF),
			wantCode:   "herdr_unavailable",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "api not_found maps to 404",
			err:        &herdr.APIError{Code: "not_found", Message: "no such agent"},
			wantCode:   "not_found",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "api pane_not_found maps to 404",
			err:        &herdr.APIError{Code: "pane_not_found", Message: "no such pane"},
			wantCode:   "not_found",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "agent_blocked maps to 409",
			err:        &herdr.APIError{Code: "agent_blocked", Message: "waiting for approval"},
			wantCode:   "agent_blocked",
			wantStatus: http.StatusConflict,
		},
		{
			name:       "agent_prompt_stalled maps to 409",
			err:        &herdr.APIError{Code: "agent_prompt_stalled"},
			wantCode:   "agent_prompt_stalled",
			wantStatus: http.StatusConflict,
		},
		{
			name:       "agent_not_ready maps to 409",
			err:        &herdr.APIError{Code: "agent_not_ready"},
			wantCode:   "agent_not_ready",
			wantStatus: http.StatusConflict,
		},
		{
			name:       "wrapped api error keeps its mapping",
			err:        fmt.Errorf("approve: %w", &herdr.APIError{Code: "agent_blocked"}),
			wantCode:   "agent_blocked",
			wantStatus: http.StatusConflict,
		},
		{
			name:       "unknown api error maps to 502, not 500",
			err:        &herdr.APIError{Code: "internal_error", Message: "boom"},
			wantCode:   "herdr_error",
			wantStatus: http.StatusBadGateway,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, status, ok := herdrErrorStatus(tc.err)
			if !ok {
				t.Fatalf("error was not classified: %v", tc.err)
			}
			if code != tc.wantCode || status != tc.wantStatus {
				t.Fatalf("got (%q, %d), want (%q, %d)", code, status, tc.wantCode, tc.wantStatus)
			}
		})
	}
}

func TestHerdrErrorStatusLeavesOtherErrorsAlone(t *testing.T) {
	if code, status, ok := herdrErrorStatus(errors.New("boom")); ok {
		t.Fatalf("plain error classified as (%q, %d)", code, status)
	}
}
