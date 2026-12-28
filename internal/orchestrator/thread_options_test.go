package orchestrator

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The server and the page find the same answers in a reply: npm test runs
// these cases on suggestedReplies.
func TestReplyOptions(t *testing.T) {
	raw, err := os.ReadFile("testdata/reply_options.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Reply string
		Options     []string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, c := range cases {
		if got := replyOptions(c.Reply); !slices.Equal(got, c.Options) {
			t.Errorf("%s: %q, want %q", c.Name, got, c.Options)
		}
	}
}
