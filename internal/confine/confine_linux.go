package confine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const self = "/proc/self/exe"

func init() {
	if len(os.Args) < 3 {
		return
	}
	switch os.Args[1] {
	case startArg:
		os.Exit(become(os.Args[2], os.Args[3:]))
	case outsideArg:
		os.Exit(ask(os.Args[2], os.Args[3:]))
	}
}

// become limits this process and makes it git. It returns only when that
// fails, or as the parent of a git that needs something outside the limit.
func become(text string, args []string) int {
	var s start
	err := json.Unmarshal([]byte(text), &s)
	if err == nil && (s.Sub >= len(args) && s.Sub > 0) {
		err = errors.New("no git command")
	}
	if err == nil && (s.SignIn || len(s.Outside) > 0) && !s.Inner {
		return withOutside(s, args)
	}
	if err == nil {
		if s.Sub >= 0 && args[s.Sub] == "push" {
			s.Write = append(s.Write, pushedTo(args[s.Sub:], os.Environ())...)
		}
		// Threads of the runtime keep their rights: this one becomes git.
		runtime.LockOSThread()
		err = limit(s.Limits)
	}
	if err == nil {
		err = syscall.Exec(s.Git, append([]string{"git"}, args...), os.Environ())
	}
	fmt.Fprintf(os.Stderr, "fatal: git was not started, as it could not be kept to its repository: %v\n", err)
	return 128
}

// The rights that change something. Those from a later version of Landlock
// are left out where the kernel does not know them (handled).
const (
	writeFile = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE
	writeAll  = writeFile | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SYM |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_REFER
	everything = writeAll | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK
)

// landlockVersion is the kernel's, 0 without Landlock.
var landlockVersion = sync.OnceValue(func() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
})

// supported reports whether Landlock is there. Before version 2 (Linux 5.19) it
// refuses to move a file to another folder, which git does.
func supported() bool { return landlockVersion() >= 2 }

// handled are the rights this kernel can take away. Without the one to
// truncate, writing to a file still needs the right to write it.
func handled() uint64 {
	if landlockVersion() < 3 {
		return everything &^ unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	return everything
}

// limit takes the right to change files from the calling thread and all it
// starts, but for what l allows.
func limit(l Limits) error {
	if !supported() {
		return errors.New("the kernel has no Landlock")
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: handled()}
	// The size is that of the first field: older kernels know no other.
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Handled_access_fs), 0)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rules := int(fd)
	defer unix.Close(rules)
	for _, path := range l.Write {
		if err := allow(rules, path, writeAll); err != nil {
			return err
		}
	}
	for _, path := range l.RemoveIn {
		if err := allow(rules, path, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR); err != nil {
			return err
		}
	}
	for _, path := range given(os.Environ()) {
		if err := allow(rules, path, writeAll); err != nil {
			return err
		}
	}
	for _, path := range []string{"/dev/null", "/dev/zero", "/dev/tty"} {
		if err := allow(rules, path, writeFile); err != nil {
			return err
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rules), 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

// allow adds a rule for path and all below it. The agent can have put a link
// in the path since the server looked: it is not followed.
func allow(rules int, path string, access uint64) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENOTDIR):
		return nil
	case errors.Is(err, unix.ELOOP):
		return fmt.Errorf("%s is reached through a symbolic link", path)
	case err != nil:
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer unix.Close(fd)
	attr := unix.LandlockPathBeneathAttr{Allowed_access: access & handled(), Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rules), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&attr)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, errno)
	}
	return nil
}

// given are the folders that the variables of a command send git's writing to:
// a temporary index, a folder for new objects.
func given(env []string) []string {
	var out []string
	for _, e := range env {
		name, value, _ := strings.Cut(e, "=")
		if !filepath.IsAbs(value) {
			continue
		}
		switch name {
		case "GIT_INDEX_FILE":
			value = filepath.Dir(value)
		case "GIT_OBJECT_DIRECTORY":
		default:
			continue
		}
		if real, err := filepath.EvalSymlinks(value); err == nil {
			out = append(out, real)
		}
	}
	return out
}

// pushedTo is the repository on this machine that a push goes to, whose
// receiving end git starts itself. The push names the folder, or a remote of
// its own with the address in the environment (worktree.pinnedRemote).
func pushedTo(args, env []string) []string {
	var out []string
	add := func(address string) {
		address = strings.TrimPrefix(address, "file://")
		if !filepath.IsAbs(address) {
			return
		}
		for _, path := range []string{address, address + ".git"} {
			if real, err := filepath.EvalSymlinks(path); err == nil {
				out = append(out, real)
			}
		}
	}
	for _, a := range args {
		add(a)
	}
	for _, e := range env {
		name, key, _ := strings.Cut(e, "=")
		if n, ok := strings.CutPrefix(name, "GIT_CONFIG_KEY_"); !ok {
			continue
		} else if _, err := strconv.Atoi(n); err != nil {
			continue
		}
		address, ok := strings.CutPrefix(key, "url.")
		if !ok {
			continue
		}
		if address, ok = strings.CutSuffix(address, ".insteadOf"); ok {
			add(address)
		}
	}
	return out
}
