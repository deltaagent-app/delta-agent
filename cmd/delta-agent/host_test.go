package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/termhost"
)

func TestRuntimeClientConfigHerdr(t *testing.T) {
	cfg := config.Config{}
	cfg.Herdr = config.HerdrConfig{Session: "platform", Binary: "herdr", Protocol: 22, AutoStart: true}
	got, err := runtimeClientConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Session != "platform" || got.Binary != "herdr" || got.Protocol != 22 || !got.AutoStart ||
		got.Socket != "" || got.ServerArgs != nil || !got.ReplaceStaleSocket {
		t.Fatalf("herdr client config = %+v", got)
	}
}

func TestRuntimeClientConfigDirect(t *testing.T) {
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
	got, err := runtimeClientConfig(cfg)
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
