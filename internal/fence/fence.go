// Package fence finds the opening tags of the reply blocks agents write.
package fence

import "strings"

// Index returns where the first opening tag marker starts in text, or -1.
// The tag must be the whole fence line and not the tail of a longer fence.
func Index(text, marker string) int {
	for off := 0; off < len(text); {
		i := strings.Index(text[off:], marker)
		if i < 0 {
			break
		}
		i += off
		off = i + 1
		if i > 0 && text[i-1] == '`' {
			continue
		}
		tail := strings.TrimLeft(text[i+len(marker):], " \t")
		if tail == "" || tail[0] == '\n' || tail[0] == '\r' {
			return i
		}
	}
	return -1
}
