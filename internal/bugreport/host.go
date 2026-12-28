package bugreport

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Host is the operating system under Delta Agent, beyond GOOS.
type Host struct {
	// Distro is the release's pretty name: "Ubuntu 24.04.1 LTS", "macOS 15.2".
	Distro string `json:"distro,omitempty"`
	Kernel string `json:"kernel,omitempty"`
	// WSL marks Linux under Windows.
	WSL bool `json:"wsl,omitempty"`
	// Container marks Delta Agent itself running in a container (its image).
	Container bool `json:"container,omitempty"`
}

// HostDetails reads the operating system's release, kernel and whether it
// is WSL or a container. What cannot be read stays empty.
func HostDetails(ctx context.Context) Host {
	var h Host
	switch runtime.GOOS {
	case "linux":
		h.Distro = osReleaseName("/etc/os-release")
		if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
			h.Kernel = strings.TrimSpace(string(raw))
		}
		lower := strings.ToLower(h.Kernel)
		h.WSL = strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
		for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
			if _, err := os.Stat(marker); err == nil {
				h.Container = true
			}
		}
	case "darwin":
		if v := command(ctx, "sw_vers", "-productVersion"); v != "" {
			h.Distro = "macOS " + v
		}
		h.Kernel = command(ctx, "uname", "-r")
	default:
		h.Kernel = command(ctx, "uname", "-r")
	}
	return h
}

// osReleaseName is PRETTY_NAME from an os-release file, else NAME and
// VERSION_ID.
func osReleaseName(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok {
			continue
		}
		vals[k] = strings.Trim(v, `"'`)
	}
	if v := vals["PRETTY_NAME"]; v != "" {
		return v
	}
	return strings.TrimSpace(vals["NAME"] + " " + vals["VERSION_ID"])
}

// command is a short command's first line of output, or "".
func command(ctx context.Context, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}
