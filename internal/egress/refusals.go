package egress

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
)

// maxRefusals bounds the destinations a Refusals keeps.
const maxRefusals = 20

// Refusals keeps the destinations a gateway refused, each once: what a check
// says at the end of its output. Its Note is a Gateway's OnBlock.
type Refusals struct {
	mu    sync.Mutex
	seen  map[string]bool
	lines []string
}

// Note keeps one refused destination.
func (r *Refusals) Note(host string, port int, reason string) {
	dest := net.JoinHostPort(host, strconv.Itoa(port))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[dest] || len(r.seen) >= maxRefusals {
		return
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	r.seen[dest] = true
	// The name is what the container sent.
	r.lines = append(r.lines, fmt.Sprintf("Delta Agent refused %s: %s", strings.Trim(strconv.Quote(dest), `"`), reason))
}

// String is a line for each destination, "" for none.
func (r *Refusals) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n")
}
