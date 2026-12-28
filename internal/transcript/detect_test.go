package transcript

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestDetectCodexLog(t *testing.T) {
	home := t.TempDir()
	session := "0199f0c1-aaaa-bbbb-cccc-1234567890ab"
	want := filepath.Join(home, ".codex", "sessions", "2026", "02", "10", "rollout-2026-02-10T09-00-00-"+session+".jsonl")
	writeFile(t, want, []byte("{\"type\":\"session_meta\"}\n"))

	got, err := DetectCodexLog(home, "/home/user/dev/demo", session)
	if err != nil {
		t.Fatalf("DetectCodexLog: %v", err)
	}
	if got != want {
		t.Fatalf("DetectCodexLog = %q, want %q", got, want)
	}

	// Direct layout is also accepted.
	home2 := t.TempDir()
	direct := filepath.Join(home2, ".codex", "sessions", session+".jsonl")
	writeFile(t, direct, nil)
	got, err = DetectCodexLog(home2, "", session)
	if err != nil {
		t.Fatalf("DetectCodexLog direct: %v", err)
	}
	if got != direct {
		t.Fatalf("DetectCodexLog direct = %q, want %q", got, direct)
	}
}

func TestDetectCodexLogErrors(t *testing.T) {
	home := t.TempDir()
	if _, err := DetectCodexLog(home, "/repo", ""); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("empty session error = %v, want ErrNoTranscript", err)
	}
	if _, err := DetectCodexLog(home, "/repo", "missing"); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("missing session error = %v, want ErrNoTranscript", err)
	}
}

func TestDetectOpenCodeDB(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	writeFile(t, want, []byte("SQLite format 3\x00"))

	got, err := DetectOpenCodeDB(home, "/home/user/dev/demo", "ses_123")
	if err != nil {
		t.Fatalf("DetectOpenCodeDB: %v", err)
	}
	if got != want {
		t.Fatalf("DetectOpenCodeDB = %q, want %q", got, want)
	}

	// The legacy dot-directory is a fallback.
	home2 := t.TempDir()
	legacy := filepath.Join(home2, ".opencode", "opencode.db")
	writeFile(t, legacy, nil)
	got, err = DetectOpenCodeDB(home2, "", "")
	if err != nil {
		t.Fatalf("DetectOpenCodeDB legacy: %v", err)
	}
	if got != legacy {
		t.Fatalf("DetectOpenCodeDB legacy = %q, want %q", got, legacy)
	}
}

func TestDetectOpenCodeDBMissing(t *testing.T) {
	if _, err := DetectOpenCodeDB(t.TempDir(), "/repo", "ses_123"); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("error = %v, want ErrNoTranscript", err)
	}
}
