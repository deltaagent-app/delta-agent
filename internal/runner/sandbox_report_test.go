//go:build unix

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The report is of this moment: an engine that stopped or was started since
// the last question counts.
func TestSandboxReport(t *testing.T) {
	oldFind, oldBox := findEngine, usableBubblewrap
	t.Cleanup(func() { findEngine, usableBubblewrap = oldFind, oldBox })
	r := testRunner(t)
	ask := func(body string) (int, runnerapi.SandboxReport) {
		t.Helper()
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathSandboxReport, bytes.NewReader([]byte(body))))
		var out runnerapi.SandboxReport
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	var preferred string
	findEngine = func(_ context.Context, p string) (container.Runtime, error) {
		preferred = p
		return container.Runtime{Name: container.Podman, Version: "podman version 6.2.1"}, nil
	}
	usableBubblewrap = func(context.Context, string) (string, error) { return "/usr/bin/bwrap", nil }
	if code, got := ask(`{"runtime":"podman"}`); code != 200 || got != (runnerapi.SandboxReport{Engine: "podman version 6.2.1"}) || preferred != "podman" {
		t.Fatalf("an engine: %d %+v, asked for %q", code, got, preferred)
	}
	findEngine = func(context.Context, string) (container.Runtime, error) {
		return container.Runtime{}, errors.New("docker info: no daemon")
	}
	code, got := ask(`{}`)
	if code != 200 || got.Engine != "" || !strings.Contains(got.Problem, "no daemon") || got.Bubblewrap != (runtime.GOOS == "linux") {
		t.Fatalf("no engine: %d %+v", code, got)
	}
	// The engine kept from before does not carry a start past the report.
	if _, err := r.engine(context.Background(), runnerapi.ContainerPolicy{}); err == nil {
		t.Error("the stopped engine still counts")
	}
	if code, _ := ask(`{"runtime":"lxc"}`); code != 400 {
		t.Errorf("an unknown engine: %d", code)
	}
}
