package bugreport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

const (
	// DefaultLogLines is how many of a log's last lines a bundle holds.
	DefaultLogLines = 1000
	// MaxLogLines bounds what a person can ask for.
	MaxLogLines = 20000
	// tailWindow is how much of a log's end is read for its last lines.
	tailWindow = 4 << 20
	// taskWindow is how much is searched for the lines naming a task, whose
	// runs may be days old.
	taskWindow = 32 << 20
	// maxLineBytes cuts a line that is mostly a payload.
	maxLineBytes = 4000
)

// LogFile is a log a bundle takes the end of.
type LogFile struct {
	// Name is the file's name in the bundle, such as server.log.
	Name string
	Path string
}

// logTail is the last n lines of the file at path, and those of its last
// taskWindow bytes that contain one of the needles (a task's and its runs'
// ids), at most n of them. A missing file is not an error: it has no lines.
func logTail(path string, n int, needles []string) (tail, matched []string, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	window := int64(tailWindow)
	if len(needles) > 0 {
		window = taskWindow
	}
	lines, err := lastLines(f, info.Size(), window)
	if err != nil {
		return nil, nil, err
	}
	tail = lines
	if len(tail) > n {
		tail = tail[len(tail)-n:]
	}
	if len(needles) > 0 {
		for _, line := range lines {
			for _, needle := range needles {
				if needle != "" && strings.Contains(line, needle) {
					matched = append(matched, line)
					break
				}
			}
		}
		if len(matched) > n {
			matched = matched[len(matched)-n:]
		}
	}
	return tail, matched, nil
}

// lastLines reads up to window bytes from the end of r and splits them into
// whole lines: a line the window starts inside is dropped.
func lastLines(r io.ReaderAt, size, window int64) ([]string, error) {
	start := max(size-window, 0)
	buf := make([]byte, size-start)
	if _, err := r.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if start > 0 {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			buf = nil
		}
	}
	text := strings.TrimRight(string(buf), "\n")
	if text == "" {
		return nil, nil
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if len(line) > maxLineBytes {
			line = line[:maxLineBytes] + fmt.Sprintf(" … [%d bytes cut]", len(line)-maxLineBytes)
		}
		lines[i] = line
	}
	return lines, nil
}
