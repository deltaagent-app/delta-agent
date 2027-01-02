package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MinBubblewrap is the oldest version with every option a box uses
// (--disable-userns).
const MinBubblewrap = "0.8.0"

// Why bubblewrap cannot carry out a recipe here (Unusable.Kind).
const (
	// BwrapMissing: it is not installed.
	BwrapMissing = "missing"
	// BwrapOld: it is older than MinBubblewrap.
	BwrapOld = "old"
	// BwrapAppArmor: AppArmor keeps it from making user namespaces, which
	// Ubuntu 23.10 and later do by default.
	BwrapAppArmor = "apparmor"
	// BwrapKernel: the kernel's settings do.
	BwrapKernel = "kernel"
	// BwrapContainer: the container Delta Agent's own image runs in does.
	BwrapContainer = "container"
	// BwrapFailed: it does not start for another reason.
	BwrapFailed = "failed"
)

// Unusable says why bubblewrap cannot start a sandbox on this machine.
type Unusable struct {
	Kind string
	// Detail is the version found, or what bwrap said.
	Detail string
}

func (u *Unusable) Error() string {
	switch u.Kind {
	case BwrapMissing:
		return "bubblewrap (bwrap) is not installed"
	case BwrapOld:
		return "bubblewrap " + u.Detail + " is too old: " + MinBubblewrap + " or later is needed"
	case BwrapAppArmor:
		return "AppArmor does not let bubblewrap make user namespaces (" + u.Detail + ")"
	case BwrapKernel:
		return "this system does not allow user namespaces (" + u.Detail + ")"
	case BwrapContainer:
		return "the container Delta Agent runs in does not let bubblewrap start a sandbox (" + u.Detail + ")"
	}
	return "bubblewrap cannot start a sandbox (" + u.Detail + ")"
}

// Remedy is what to do about it, in words.
func (u *Unusable) Remedy() string {
	switch u.Kind {
	case BwrapMissing:
		return "install the package bubblewrap"
	case BwrapOld:
		return "install a newer bubblewrap"
	case BwrapAppArmor:
		return "give bwrap an AppArmor profile that allows them"
	case BwrapKernel:
		return "allow unprivileged user namespaces in the kernel's settings (sysctl)"
	case BwrapContainer:
		return "start that container with compose.sandbox.yaml added, which holds the settings it needs " +
			"(docs/guides/remote.md, \"The project sandbox in the container\", says what they open)"
	}
	return "see what bwrap says"
}

// bwrapProbeTimeout bounds each of the two commands of Bubblewrap.
const bwrapProbeTimeout = 10 * time.Second

// sysctlRoot is where the kernel's settings are; a test has its own.
var sysctlRoot = "/proc/sys/"

var bwrapVersionRE = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// Bubblewrap checks that bin, a name or a path, is new enough and can start a
// sandbox with the isolation of a run, and returns its path. Any other answer
// is an *Unusable.
func Bubblewrap(ctx context.Context, bin string) (string, error) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", &Unusable{Kind: BwrapMissing}
	}
	out, err := runProbe(ctx, path, "--version")
	if err != nil {
		return "", &Unusable{Kind: BwrapFailed, Detail: err.Error()}
	}
	version := bwrapVersionRE.FindString(out)
	if !versionAtLeast(version, MinBubblewrap) {
		return "", &Unusable{Kind: BwrapOld, Detail: strings.TrimSpace(out)}
	}
	args := append(boxIsolation(false), "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "--", "true")
	if _, err := runProbe(ctx, path, args...); err != nil {
		return "", blockedBy(err)
	}
	return path, nil
}

func runProbe(ctx context.Context, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bwrapProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err == nil {
		return string(out), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if said := strings.TrimSpace(string(exit.Stderr)); said != "" {
			return "", errors.New(said)
		}
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("no answer: %w", ctx.Err())
	}
	return "", err
}

// apparmorRestricts is the setting Ubuntu keeps user namespaces back with.
const apparmorRestricts = "kernel.apparmor_restrict_unprivileged_userns"

// AppArmorRestricts reports whether this machine gives user namespaces only to
// programs with an AppArmor profile for them. Ubuntu's profile for bwrap takes
// the rights away again from what runs inside, so there no box starts in
// another.
func AppArmorRestricts() bool { return kernelSetting(apparmorRestricts) == "1" }

// kernelSetting is the value of a sysctl, "" when the kernel has none.
func kernelSetting(name string) string {
	raw, err := os.ReadFile(sysctlRoot + strings.ReplaceAll(name, ".", "/"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// InOwnImage reports that Delta Agent runs in its own container image, whose
// Dockerfile sets DELTA_AGENT_IN_CONTAINER.
func InOwnImage() bool { return os.Getenv("DELTA_AGENT_IN_CONTAINER") == "1" }

// blockedBy names the setting that explains a sandbox that did not start.
func blockedBy(err error) *Unusable {
	for _, s := range []struct{ name, off, kind string }{
		{"kernel.unprivileged_userns_clone", "0", BwrapKernel},
		{"user.max_user_namespaces", "0", BwrapKernel},
		{apparmorRestricts, "1", BwrapAppArmor},
	} {
		if s.kind == BwrapAppArmor && InOwnImage() {
			// The container's own settings come first; the setting is the
			// host's, and the guide has the profile for it.
			break
		}
		if kernelSetting(s.name) == s.off {
			return &Unusable{Kind: s.kind, Detail: s.name + " is " + s.off + "; " + err.Error()}
		}
	}
	if InOwnImage() {
		return &Unusable{Kind: BwrapContainer, Detail: err.Error()}
	}
	return &Unusable{Kind: BwrapFailed, Detail: err.Error()}
}

func versionAtLeast(version, least string) bool {
	v, l := bwrapVersionRE.FindStringSubmatch(version), bwrapVersionRE.FindStringSubmatch(least)
	if v == nil || l == nil {
		return false
	}
	for i := 1; i < len(v); i++ {
		a, _ := strconv.Atoi(v[i])
		b, _ := strconv.Atoi(l[i])
		if a != b {
			return a > b
		}
	}
	return true
}
