// Package buildid identifies the build a Delta Agent process runs, so the
// server can tell when its built-in terminal host still runs code from before
// its own. A running host keeps the binary it started from: a
// rebuild that replaces the file on disk, or a restarted server, never
// changes the code inside it.
package buildid

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"runtime"
	"time"
)

// Info identifies the build one process runs.
type Info struct {
	// Version is the binary's semver version string (1.4.2). A
	// host reports it as its ping's version, not inside the build.
	Version string `json:"-"`
	// ID is the first 16 hex digits of the SHA-256 of the executable the
	// process runs. Two processes run the same code exactly when their IDs
	// match. Empty when the executable could not be read.
	ID string `json:"id,omitempty"`
	// Built is the executable's modification time: when it was built or
	// installed. It orders two different builds.
	Built time.Time `json:"built,omitzero"`
	// Started is when the process started.
	Started time.Time `json:"started,omitzero"`
}

// Known reports whether info identifies a build at all.
func (i Info) Known() bool { return i.ID != "" || i.Version != "" }

// Self identifies the running process. Call it once, as the process starts:
// it reads the whole executable. On Linux that is /proc/self/exe, which
// still opens the file the process started from after a rebuild replaced it.
func Self(version string) Info {
	info := Info{Version: version, Started: time.Now().UTC().Truncate(time.Second)}
	f, err := os.Open(selfPath())
	if err != nil {
		return info
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil {
		info.Built = st.ModTime().UTC().Truncate(time.Second)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err == nil {
		info.ID = hex.EncodeToString(h.Sum(nil))[:16]
	}
	return info
}

func selfPath() string {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/proc/self/exe"); err == nil {
			return "/proc/self/exe"
		}
	}
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	return path
}

// CapabilityKey names the build in a terminal host's ping capabilities.
const CapabilityKey = "build"

// FromCapabilities reads the build a terminal host reported in its ping.
// version is the ping's version. reported is false for a host that reports
// no build: one built before hosts reported theirs (or herdr).
func FromCapabilities(version string, caps map[string]any) (info Info, reported bool) {
	raw, ok := caps[CapabilityKey]
	if !ok {
		return Info{Version: version}, false
	}
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, &info)
	}
	info.Version = version
	return info, true
}

// Status is how a terminal host's build compares with the server's.
type Status string

const (
	// Current: the host runs the server's build.
	Current Status = "current"
	// Older: the host runs a build from before the server's.
	Older Status = "older"
	// Other: the host runs a different build that is not known to be older,
	// such as one built after the server's.
	Other Status = "other"
)

// Compare says how a host's build compares with the server's. reported comes
// from FromCapabilities.
func Compare(server, host Info, reported bool) Status {
	if !reported {
		// Hosts report their build since this package exists, so a host that
		// reports none runs code from before the server's.
		return Older
	}
	if host.ID != "" && server.ID != "" {
		if host.ID == server.ID {
			return Current
		}
	} else if host.Version == server.Version {
		// One side could not read its executable; the version string is all
		// there is to go by.
		return Current
	}
	if !host.Built.IsZero() && !server.Built.IsZero() && host.Built.Before(server.Built) {
		return Older
	}
	return Other
}
