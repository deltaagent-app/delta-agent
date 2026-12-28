package scratchpad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestServeRemoteCleansTheExpectedDirectory(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	payload, _ := json.Marshal(RemoteRequest{Workdir: repo, SessionID: testSession, Path: dir})
	var out bytes.Buffer
	if err := c.ServeRemote(context.Background(), bytes.NewReader(payload), &out); err != nil {
		t.Fatal(err)
	}
	result, err := DecodeRemoteResult(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCleaned || result.BytesFreed != 7 || result.Path != dir {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratchpad still exists: %v", err)
	}
}

func TestCleanRemoteKeepsReferencedOrUnscannedScratchpad(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	for name, req := range map[string]RemoteRequest{
		"referenced":   {Referenced: true},
		"scan stopped": {ReferenceError: "inspect scratchpad references: scratchpad reference scan was incomplete"},
	} {
		t.Run(name, func(t *testing.T) {
			c, repo, dir := testCleaner(t)
			makeScratchpad(t, dir)
			req.Workdir, req.SessionID, req.Path = repo, testSession, dir
			result := c.CleanRemote(context.Background(), req)
			if result.Status != StatusError || result.Err == nil {
				t.Fatalf("result = %+v", result)
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("scratchpad removed: %v", err)
			}
		})
	}
}

func TestCleanRemoteReportsMissingEvenWhenReferenced(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	result := c.CleanRemote(context.Background(), RemoteRequest{
		Workdir: repo, SessionID: testSession, Path: dir, Referenced: true,
	})
	if result.Status != StatusMissing {
		t.Fatalf("result = %+v", result)
	}
}

// The reference verdict is about the server's path; another derivation
// (another uid, another slug) must not be removed on its strength.
func TestCleanRemoteRefusesAnotherPath(t *testing.T) {
	if !supportedPlatform() {
		t.Skip("process inspection is unsupported")
	}
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	result := c.CleanRemote(context.Background(), RemoteRequest{
		Workdir: repo, SessionID: testSession, Path: dir + "-other",
	})
	if result.Status != StatusError || result.Err == nil || !strings.Contains(result.Err.Error(), "server expected") {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("scratchpad removed: %v", err)
	}
}

func TestRemoteResultRejectsUnknownStatus(t *testing.T) {
	result, err := DecodeRemoteResult([]byte(`{"status":"gone"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusError || result.Err == nil {
		t.Fatalf("result = %+v", result)
	}
}
