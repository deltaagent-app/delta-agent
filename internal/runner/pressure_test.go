//go:build unix

package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The runner answers its memory pressure from its own file, and says when
// the kernel has no pressure information.
func TestPressureReportsMemoryPressure(t *testing.T) {
	r := testRunner(t)
	path := filepath.Join(t.TempDir(), "memory")
	old := memoryPressurePath
	memoryPressurePath = path
	t.Cleanup(func() { memoryPressurePath = old })
	write := func(avg10 string) {
		body := "some avg10=" + avg10 + " avg60=1.00 avg300=1.00 total=100\n" +
			"full avg10=0.00 avg60=0.00 avg300=0.00 total=10\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() runnerapi.PressureResponse {
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, runnerapi.PathPressure, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		var out runnerapi.PressureResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	write("34.56")
	if got := read(); !got.Available || got.Avg10 != 34.56 {
		t.Fatalf("pressure = %+v, want 34.56 available", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Available {
		t.Fatalf("pressure without a file = %+v, want unavailable", got)
	}
}
