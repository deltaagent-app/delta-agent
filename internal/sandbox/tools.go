package sandbox

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/container"
)

// Program is an agent's CLI on this machine as a box runs it.
type Program struct {
	// Path is what to run inside.
	Path string
	// Mounts and Dirs are for Box.Tools and Box.Dirs. Both are empty for a
	// program of the system, which every box has.
	Mounts []container.Mount
	Dirs   []string
}

// FindProgram works out what the program at path needs: the file itself, for
// a Node package its node_modules folder, and for a script its interpreter.
// Anything else it uses has to be in a tool folder.
func FindProgram(path string) (Program, error) {
	if !filepath.IsAbs(path) {
		return Program{}, fmt.Errorf("%s is not an absolute path", path)
	}
	path = filepath.Clean(path)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Program{}, err
	}
	if isSnap(real) {
		return Program{}, snapError(path)
	}
	p := Program{Path: path, Dirs: []string{filepath.Dir(path)}}
	interpreter, err := interpreterOf(real, filepath.Dir(path))
	if err != nil {
		return Program{}, err
	}
	switch {
	case inSystem(path) && inSystem(real):
		p.Dirs = nil
	case inSystem(real):
		// A script finds its own files from where it really is.
		p.Path, p.Dirs = real, nil
	default:
		if root := nodeModules(real); root != "" {
			p.Path = real
			p.Mounts = append(p.Mounts, container.Mount{Source: root, ReadOnly: true})
			break
		}
		p.Mounts = append(p.Mounts, container.Mount{Source: real, Target: path, ReadOnly: true})
	}
	if interpreter != "" && !inSystem(interpreter) {
		file, err := filepath.EvalSymlinks(interpreter)
		if err != nil {
			return Program{}, err
		}
		if isSnap(file) {
			return Program{}, snapError(interpreter)
		}
		p.Mounts = append(p.Mounts, container.Mount{Source: file, Target: interpreter, ReadOnly: true})
		if dir := filepath.Dir(interpreter); len(p.Dirs) == 0 || p.Dirs[0] != dir {
			p.Dirs = append(p.Dirs, dir)
		}
	}
	return p, nil
}

// isSnap reports whether real, a path without links, is the program behind
// every command in /snap/bin: snap, or snapd where the first is a link to it.
// Both need rights no box has.
func isSnap(real string) bool {
	name := filepath.Base(real)
	return name == "snap" || name == "snapd"
}

func snapError(path string) error {
	return fmt.Errorf("%s is a snap, which cannot run in the sandbox: install it another way, such as with its maker's installer", path)
}

// inSystem reports a path every box has (Box.Args).
func inSystem(path string) bool {
	for _, dir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"} {
		if under(path, dir) {
			return true
		}
	}
	return false
}

// nodeModules is the outermost node_modules folder path is in: a package
// manager's links between packages stay inside it.
func nodeModules(path string) string {
	before, _, ok := strings.Cut(path, "/node_modules/")
	if !ok {
		return ""
	}
	return before + "/node_modules"
}

// interpreterOf is the program a script starts with, "" for a binary. One
// that env finds on PATH is looked for beside the script first, where version
// managers put it.
func interpreterOf(file, beside string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, 256)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line, ok := strings.CutPrefix(line, "#!")
	fields := strings.Fields(line)
	if !ok || len(fields) == 0 {
		return "", nil
	}
	if filepath.Base(fields[0]) != "env" {
		return fields[0], nil
	}
	for _, name := range fields[1:] {
		if strings.HasPrefix(name, "-") || strings.Contains(name, "=") {
			continue
		}
		if info, err := os.Stat(filepath.Join(beside, name)); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return filepath.Join(beside, name), nil
		}
		found, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("%s needs %s, which is not on the server's PATH", file, name)
		}
		return filepath.Abs(found)
	}
	return "", nil
}

// ToolFolders are the folders a person shares with every box ([sandbox]
// tool_folders): each read-only at its own path, with its bin folder, or
// itself without one, on PATH. They must exist.
func ToolFolders(folders []string) (mounts []container.Mount, dirs []string, err error) {
	for _, f := range folders {
		info, err := os.Stat(f)
		if err != nil {
			return nil, nil, fmt.Errorf("[sandbox] tool_folders: %w", err)
		}
		if !info.IsDir() {
			return nil, nil, fmt.Errorf("[sandbox] tool_folders: %s is not a folder", f)
		}
		mounts = append(mounts, container.Mount{Source: f, ReadOnly: true})
		dir := f
		if info, err := os.Stat(filepath.Join(f, "bin")); err == nil && info.IsDir() {
			dir = filepath.Join(f, "bin")
		}
		dirs = append(dirs, dir)
	}
	return mounts, dirs, nil
}
