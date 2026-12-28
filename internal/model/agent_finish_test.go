package model

import "testing"

func TestBranchProtected(t *testing.T) {
	for _, c := range []struct {
		names  []string
		branch string
		want   bool
	}{
		{nil, "main", false},
		{[]string{"main"}, "main", true},
		{[]string{"main"}, "Main", true},
		{[]string{"MAIN"}, "main", true},
		{[]string{"main"}, "maintenance", false},
		{[]string{"main"}, "feature/main", false},
		{[]string{"develop", "release/*"}, "release/2.1", true},
		{[]string{"release/*"}, "release/2.1/fix", true},
		{[]string{"release/*"}, "release", false},
		{[]string{"*-stable"}, "v2-stable", true},
		{[]string{"*-stable"}, "v2-stable-old", false},
		{[]string{"v*-lts-*"}, "v2-lts-eu", true},
		{[]string{"v*-lts-*"}, "v2-eu", false},
		{[]string{"a*a"}, "a", false},
		{[]string{"*"}, "anything/at/all", true},
	} {
		if got := BranchProtected(c.names, c.branch); got != c.want {
			t.Errorf("%q protects %q: %v", c.names, c.branch, got)
		}
	}
}
