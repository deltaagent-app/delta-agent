package egress

import (
	"fmt"
	"strings"
	"testing"
)

func TestRefusals(t *testing.T) {
	var r Refusals
	if got := r.String(); got != "" {
		t.Fatalf("nothing refused says %q", got)
	}
	r.Note("a.test", 443, "not listed")
	r.Note("a.test", 443, "not listed")
	r.Note("a.test\x1b[2J", 80, "not listed")
	want := "Delta Agent refused a.test:443: not listed\n" + `Delta Agent refused a.test\x1b[2J:80: not listed`
	if got := r.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range 100 {
		r.Note(fmt.Sprintf("h%d.test", i), 443, "not listed")
	}
	if n := strings.Count(r.String(), "\n") + 1; n != maxRefusals {
		t.Fatalf("%d lines, want %d", n, maxRefusals)
	}
}
