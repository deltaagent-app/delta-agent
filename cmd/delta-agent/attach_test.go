package main

import "testing"

func TestAttachTarget(t *testing.T) {
	tests := map[string]string{
		"tsk_abcdefghijklmnop":   "task-ijklmnop",
		" tsk_abcdefghijklmnop ": "task-ijklmnop",
		"task-ijklmnop":          "task-ijklmnop",
		"fix-the-login-ab12":     "fix-the-login-ab12",
		"w3:p1":                  "w3:p1",
	}
	for in, want := range tests {
		if got := attachTarget(in); got != want {
			t.Errorf("attachTarget(%q) = %q, want %q", in, got, want)
		}
	}
}
