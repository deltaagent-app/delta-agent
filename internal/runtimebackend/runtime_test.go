package runtimebackend

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/termhost"
)

func TestClientConfigHerdr(t *testing.T) {
	cfg := config.Config{}
	cfg.Herdr = config.HerdrConfig{Session: "platform", Binary: "herdr", Protocol: 22, AutoStart: true}
	got, err := ClientConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Session != "platform" || got.Binary != "herdr" || got.Protocol != 22 || !got.AutoStart ||
		got.Socket != "" || got.ServerArgs != nil || !got.ReplaceStaleSocket || !got.AcceptNewer {
		t.Fatalf("herdr client config = %+v", got)
	}
}

// config cannot import termhost, so it states on its own where the built-in
// host runs. A host that gains a system must change both.
func TestFreshBackendFollowsTheHost(t *testing.T) {
	want := config.BackendHerdr
	if termhost.Supported() {
		want = config.BackendDirect
	}
	if got := config.FreshBackend(); got != want {
		t.Errorf("FreshBackend = %q, want %q: the built-in host is supported here: %v", got, want, termhost.Supported())
	}
}

// The shared default is spelled in config too.
func TestHerdrProtocolDefault(t *testing.T) {
	if got := config.Defaults().Herdr.Protocol; got != herdr.MinProtocol {
		t.Errorf("[herdr] protocol defaults to %d, herdr.MinProtocol is %d", got, herdr.MinProtocol)
	}
}

func TestClientConfigDirect(t *testing.T) {
	if !termhost.Supported() {
		t.Skip("the terminal host needs Linux or macOS")
	}
	off := false
	cfg := config.Config{}
	cfg.TaskScope.Enabled = &off
	cfg.Storage.DataDir = "/data/platform"
	cfg.Runtime = config.RuntimeConfig{
		Backend: config.BackendDirect, HostSocket: "/run/x/host.sock", HostRows: 50, HostCols: 200,
	}
	got, err := ClientConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	want := []string{"host", "serve", "--socket", "/run/x/host.sock", "--rows", "50", "--cols", "200"}
	if got.Binary != self || !reflect.DeepEqual(got.ServerArgs, want) {
		t.Fatalf("binary %q args %q, want %q %q", got.Binary, got.ServerArgs, self, want)
	}
	if got.Socket != "/run/x/host.sock" || got.LogPath != "/data/platform/host.log" ||
		got.Protocol != termhost.Protocol || !got.AutoStart || !got.ReplaceStaleSocket {
		t.Fatalf("direct client config = %+v", got)
	}
}
