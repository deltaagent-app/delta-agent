package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/instancelock"
)

func TestServeRefusesNativeWindowsWithSupportedPath(t *testing.T) {
	if msg := servePlatformMessage("linux"); msg != "" {
		t.Fatalf("linux = %q, want no refusal", msg)
	}
	if msg := servePlatformMessage("darwin"); msg != "" {
		t.Fatalf("darwin = %q, want no refusal", msg)
	}
	// On a Windows host the early refusal returns before config, data dirs
	// or the lock are touched, with the message instead of a lock error.
	onHost(t, "windows", false)
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	code := runServe(nil)
	_ = w.Close()
	os.Stderr = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	text := string(out)
	for _, want := range []string{"native Windows", "WSL 2", "Windows browser", "/mnt/c"} {
		if !strings.Contains(text, want) {
			t.Fatalf("message = %q, want %q", text, want)
		}
	}
}

func TestLockErrorTitleOnlyCallsHeldLocksRunning(t *testing.T) {
	if got := lockErrorTitle(instancelock.ErrLocked); got != "another instance is running" {
		t.Fatalf("held lock title = %q", got)
	}
	if got := lockErrorTitle(errors.New("permission denied")); got == "another instance is running" || got == "" {
		t.Fatalf("other lock error title = %q", got)
	}
}
