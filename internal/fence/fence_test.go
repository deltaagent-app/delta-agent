package fence

import "testing"

func TestIndex(t *testing.T) {
	const marker = "```delta-agent:issue"
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{"own line", "a\n" + marker + "\nbody", 2},
		{"trailing space", marker + " \t\r\n", 0},
		{"end of text", marker, 0},
		{"longer tag", marker + "s\n", -1},
		{"longer fence", "`" + marker + "\n", -1},
		{"second match", marker + "s\n" + marker + "\n", len(marker) + 2},
		{"none", "text", -1},
	} {
		if got := Index(tc.text, marker); got != tc.want {
			t.Errorf("%s: Index = %d, want %d", tc.name, got, tc.want)
		}
	}
}
