package buildid

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSelfHashesTheRunningExecutable(t *testing.T) {
	a, b := Self("v1"), Self("v1")
	if len(a.ID) != 16 {
		t.Fatalf("ID = %q, want 16 hex digits", a.ID)
	}
	if a.ID != b.ID {
		t.Fatalf("the same executable hashed to %q and %q", a.ID, b.ID)
	}
	if a.Built.IsZero() || a.Started.IsZero() || a.Version != "v1" {
		t.Fatalf("Self = %+v, want built, started and version", a)
	}
}

func TestCapabilitiesRoundTrip(t *testing.T) {
	built := time.Date(2026, 12, 6, 11, 21, 1, 0, time.UTC)
	started := time.Date(2026, 12, 6, 12, 24, 12, 0, time.UTC)
	sent := Info{Version: "069c8d4", ID: "0123456789abcdef", Built: built, Started: started}
	// The host's ping marshals its build into the capabilities, the client
	// decodes them into a map.
	b, err := json.Marshal(map[string]any{CapabilityKey: sent})
	if err != nil {
		t.Fatal(err)
	}
	var caps map[string]any
	if err := json.Unmarshal(b, &caps); err != nil {
		t.Fatal(err)
	}
	got, reported := FromCapabilities("069c8d4", caps)
	if !reported {
		t.Fatal("reported = false for a host that sent its build")
	}
	if got.ID != sent.ID || !got.Built.Equal(built) || !got.Started.Equal(started) || got.Version != "069c8d4" {
		t.Fatalf("FromCapabilities = %+v, want %+v", got, sent)
	}
	if _, reported := FromCapabilities("069c8d4", map[string]any{"host": "platform"}); reported {
		t.Fatal("reported = true for a host that sent no build")
	}
	if _, reported := FromCapabilities("0.9.0", nil); reported {
		t.Fatal("reported = true for nil capabilities")
	}
}

func TestCompare(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.UTC) }
	server := Info{Version: "30c0d02", ID: "bbbbbbbbbbbbbbbb", Built: day(7)}
	cases := []struct {
		name     string
		host     Info
		reported bool
		want     Status
	}{
		{"same build", Info{Version: "30c0d02", ID: server.ID, Built: day(6)}, true, Current},
		// A rebuild of the same code is the same build, whatever its mtime.
		{"same bytes, other version string", Info{Version: "dev", ID: server.ID}, true, Current},
		{"older build", Info{Version: "069c8d4", ID: "aaaaaaaaaaaaaaaa", Built: day(6)}, true, Older},
		// A dirty tree builds the same version string from other code.
		{"same version, older bytes", Info{Version: "30c0d02", ID: "aaaaaaaaaaaaaaaa", Built: day(6)}, true, Older},
		{"newer build", Info{Version: "9f00000", ID: "cccccccccccccccc", Built: day(8)}, true, Other},
		{"different build of unknown age", Info{Version: "9f00000", ID: "cccccccccccccccc"}, true, Other},
		{"host predates build reporting", Info{Version: "069c8d4"}, false, Older},
		{"host predates build reporting, same version", Info{Version: "30c0d02"}, false, Older},
		{"unreadable executable, same version", Info{Version: "30c0d02", Built: day(6)}, true, Current},
		{"unreadable executable, older version", Info{Version: "069c8d4", Built: day(6)}, true, Older},
	}
	for _, tc := range cases {
		if got := Compare(server, tc.host, tc.reported); got != tc.want {
			t.Errorf("%s: Compare = %q, want %q", tc.name, got, tc.want)
		}
	}
}
