package agentbridge

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
)

// Dir is the folder of the bridges in a data directory: the server's own, or
// a runner's for the runs there.
const Dir = "bridge"

// Files are the files of one run's bridge.
type Files struct{ Spec, Socket, Exit string }

// FilesOf names the files of the run key in dataDir. key is a file name, not
// a path.
func FilesOf(dataDir, key string) Files {
	base := filepath.Join(dataDir, Dir, key)
	return Files{Spec: base + ".json", Socket: base + ".sock", Exit: base + ".exit"}
}

// All are the paths of every file.
func (f Files) All() []string { return []string{f.Spec, f.Socket, f.Exit} }

// Missing tells from an error to dial a bridge's socket that no bridge serves
// it.
func Missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}
