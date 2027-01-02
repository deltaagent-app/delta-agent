package container

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
)

// Instance labels the containers of one Delta Agent instance: a hash of its
// data directory, so two instances on one machine never sweep each other's.
func Instance(dataDir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dataDir)))
	return hex.EncodeToString(sum[:])[:12]
}

// NeedsPasswd reports an engine that runs the container as the operator's
// uid without naming it: a rootful Docker. Podman's keep-id adds the entry
// itself, and a rootless Docker runs as its root. A container of an image
// that names the uid (Spec.AgentGroups) mounts none even here.
func (r Runtime) NeedsPasswd() bool { return r.Name != Podman && !r.Rootless }

// AgentIsRoot reports an engine that runs the agent as the container's
// root: a rootless Docker, whose root is the operator on the host.
func (r Runtime) AgentIsRoot() bool { return r.Name == Docker && r.Rootless }

// EnsureHome creates the container home, private to the operator,
// and on its first use gives git the operator's name and address there so
// the agent's commits are attributed as they are on the host.
func EnsureHome(home string) error {
	if !filepath.IsAbs(home) {
		return fmt.Errorf("container home %q is not an absolute path", home)
	}
	if err := homefs.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create container home: %w", err)
	}
	gitconfig := filepath.Join(home, ".gitconfig")
	if _, err := homefs.Lstat(gitconfig); err == nil || !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var b strings.Builder
	for _, key := range []string{"user.name", "user.email"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, "git", "config", "--global", "--get", key).Output()
		cancel()
		value := strings.TrimSpace(string(out))
		if err != nil || value == "" || strings.ContainsAny(value, "\n\"\\") {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("# Written by Delta Agent from your own git identity on first use.\n[user]\n")
		}
		fmt.Fprintf(&b, "\t%s = \"%s\"\n", strings.TrimPrefix(key, "user."), value)
	}
	if b.Len() == 0 {
		return nil
	}
	if err := homefs.WriteFile(gitconfig, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write container git identity: %w", err)
	}
	return nil
}

// WriteUserFiles writes into dir the passwd and group files a rootful Docker
// container mounts (Spec.UserFile, Spec.GroupFile), naming the operator's uid and
// gid with home as its home directory.
func WriteUserFiles(dir, home string) (userFile, groupFile string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	uid, gid := os.Getuid(), os.Getgid()
	name, gname := "agent", "agent"
	if u, err := user.Current(); err == nil && passwdNameOK(u.Username) {
		name = u.Username
	}
	if g, err := user.LookupGroupId(strconv.Itoa(gid)); err == nil && passwdNameOK(g.Name) {
		gname = g.Name
	}
	if name == "root" {
		name = "agent"
	}
	if gname == "root" {
		gname = "agent"
	}
	pw := "root:x:0:0:root:/root:/bin/sh\n"
	gr := "root:x:0:\n"
	if uid != 0 {
		pw += fmt.Sprintf("%s:x:%d:%d:Delta Agent agent:%s:/bin/sh\n", name, uid, gid, home)
	}
	if gid != 0 {
		gr += fmt.Sprintf("%s:x:%d:\n", gname, gid)
	}
	userFile, groupFile = filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	for path, body := range map[string]string{userFile: pw, groupFile: gr} {
		if cur, err := os.ReadFile(path); err == nil && string(cur) == body {
			continue
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
			return "", "", err
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return "", "", err
		}
	}
	return userFile, groupFile, nil
}

// passwdNameOK keeps a name a passwd line can hold.
func passwdNameOK(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r == '-' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
