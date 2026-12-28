//go:build unix

package container

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The relay container runs detached as the container's root without
// capabilities, mounts the gateway's volume where the socket goes, and
// forwards to the port through the engine's name for this machine; on a
// Linux engine it shares this machine's network instead.
func TestRelayArgs(t *testing.T) {
	labels := map[string]string{"dev.platform.instance": "abc"}
	cases := []struct {
		name string
		rt   Runtime
		want []string
		not  []string
	}{
		{"docker in a VM", Runtime{Name: Docker, VM: true},
			[]string{"run --rm --init -d --name platform-gw-run_1 --label dev.platform.gateway.port=40123 --label dev.platform.instance=abc " +
				"--security-opt no-new-privileges --cap-drop ALL --user 0:0 " +
				"--mount type=volume,source=platform-gw-run_1,target=/run/platform img:1 socat " +
				"UNIX-LISTEN:/run/platform/gw.sock,fork,unlink-early,mode=666 TCP:host.docker.internal:40123,connect-timeout=10"},
			[]string{"--network"}},
		{"podman in a VM", Runtime{Name: Podman, VM: true, Rootless: true},
			[]string{"--user 0:0 --security-opt label=disable", "TCP:host.containers.internal:40123"},
			[]string{"keep-id", "--network"}},
	}
	if runtime.GOOS == "linux" {
		cases = append(cases, struct {
			name string
			rt   Runtime
			want []string
			not  []string
		}{"docker on this machine", Runtime{Name: Docker},
			[]string{"--network host", "TCP:127.0.0.1:40123"}, []string{"host.docker.internal"}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, err := RelayArgs(c.rt, "platform-gw-run_1", "platform-gw-run_1", "img:1", 40123, labels)
			if err != nil {
				t.Fatal(err)
			}
			line := strings.Join(args, " ")
			for _, w := range c.want {
				if !strings.Contains(line, w) {
					t.Errorf("relay argv lacks %q:\n%s", w, line)
				}
			}
			for _, n := range c.not {
				if strings.Contains(line, n) {
					t.Errorf("relay argv has %q:\n%s", n, line)
				}
			}
		})
	}
	if _, err := RelayArgs(Runtime{Name: Docker}, "n", "bad volume", "img", 1, nil); err == nil {
		t.Error("a volume name with a space was taken")
	}
	if _, err := RelayArgs(Runtime{Name: Docker}, "n", "v", "img", 0, nil); err == nil {
		t.Error("port 0 was taken")
	}
}

// A volume mount is read-only where asked and takes plain names only.
func TestVolumeMount(t *testing.T) {
	opt, err := mountOption(Mount{Volume: "platform-gw-run_1", Target: "/run/platform", ReadOnly: true})
	if err != nil || opt != "type=volume,source=platform-gw-run_1,target=/run/platform,readonly" {
		t.Fatalf("mount = %q, %v", opt, err)
	}
	for _, m := range []Mount{
		{Volume: "-v", Target: "/x"},
		{Volume: "a,b", Target: "/x"},
		{Volume: "../x", Target: "/x"},
		{Volume: "ok", Target: "relative"},
		{Volume: "ok", Target: "/a,b"},
	} {
		if _, err := mountOption(m); err == nil {
			t.Errorf("mount %+v was taken", m)
		}
	}
}

// The relay transport is used where the engine runs containers in a VM,
// and either can be forced.
func TestTransport(t *testing.T) {
	t.Setenv(TransportEnv, "")
	if got := Transport(Runtime{Name: Docker, VM: true}); got != TransportRelay {
		t.Errorf("VM engine transport = %q", got)
	}
	want := TransportSocket
	if runtime.GOOS != "linux" {
		want = TransportRelay
	}
	if got := Transport(Runtime{Name: Docker}); got != want {
		t.Errorf("local engine transport = %q, want %q on %s", got, want, runtime.GOOS)
	}
	t.Setenv(TransportEnv, "relay")
	if got := Transport(Runtime{Name: Docker}); got != TransportRelay {
		t.Errorf("forced relay = %q", got)
	}
	t.Setenv(TransportEnv, "socket")
	if got := Transport(Runtime{Name: Docker, VM: true}); got != TransportSocket {
		t.Errorf("forced socket = %q", got)
	}
}

// Find tells an engine on another kernel (Docker Desktop for Linux, a
// remote engine) from one on this machine's.
func TestFindDetectsVM(t *testing.T) {
	old := localKernel
	t.Cleanup(func() { localKernel = old })
	localKernel = func() string { return "6.18.1-arch1-1" }
	for _, c := range []struct {
		info string
		vm   bool
	}{
		{"6.18.1-arch1-1|[\"name=seccomp\"]", false},
		{"6.10.14-linuxkit|[\"name=seccomp\"]", true},
		{"|[\"name=rootless\"]", false},
		{"[\"name=seccomp\"]", false},
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "docker")
		body := "#!/bin/sh\ncase \"$1\" in --version) echo 'Docker version 29.0.0';; info) printf '%s\\n' '" + c.info + "';; esac\n"
		if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		oldScript := isScript
		isScript = func(string) bool { return false }
		rt, err := Find(context.Background(), Docker)
		isScript = oldScript
		if err != nil {
			t.Fatal(err)
		}
		if rt.VM != c.vm {
			t.Errorf("info %q: VM = %v, want %v", c.info, rt.VM, c.vm)
		}
	}
}

// A listener on this machine's loopback is out of reach of a local
// engine's containers; one beyond it, or any listener under an engine in a
// VM, is reached.
func TestListenerReach(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("every engine runs in a VM here")
	}
	local := Runtime{Name: Docker}
	for addr, want := range map[string]bool{
		"127.0.0.1:8789":    false,
		"[::1]:8789":        false,
		"localhost:8789":    false,
		"0.0.0.0:8789":      true,
		":8789":             true,
		"[::]:8789":         true,
		"192.168.1.20:8789": true,
	} {
		if _, got := ListenerReach(local, addr); got != want {
			t.Errorf("ListenerReach(local, %q) = %v, want %v", addr, got, want)
		}
	}
	how, got := ListenerReach(Runtime{Name: Podman, VM: true}, "127.0.0.1:8789")
	if text := i18n.Render(how); !got || !strings.Contains(text, "host.containers.internal") {
		t.Errorf("VM engine: %q, %v", text, got)
	}
}
