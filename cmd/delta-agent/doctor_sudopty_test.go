package main

import "testing"

func TestSudoUsesPty(t *testing.T) {
	const v1915 = "Sudo version 1.9.15p5\nSudoers policy plugin version 1.9.15p5\n"
	const v198 = "Sudo version 1.9.8p2\n"
	const global = "Matching Defaults entries for dev on host:\n    env_reset, mail_badpass,\n    secure_path=/usr/local/sbin\\:/usr/bin, use_pty\n\n"
	const rule = "User dev may run the following commands on host:\n    (platform-agent) NOPASSWD: SETENV: ALL\n    (ALL : ALL) ALL\n"
	cases := []struct {
		name, list, ver string
		want            bool
	}{
		{"ubuntu default, no override", global + rule, v1915, true},
		{"runas override", global + "Runas and Command-specific defaults for dev:\n    Defaults>platform-agent !use_pty\n\n" + rule, v1915, false},
		{"override for another account", global + "Runas and Command-specific defaults for dev:\n    Defaults>other !use_pty\n\n" + rule, v1915, true},
		{"override for ALL", global + "Runas and Command-specific defaults for dev:\n    Defaults>ALL !use_pty\n\n" + rule, v1915, false},
		{"runas list", global + "Runas and Command-specific defaults for dev:\n    Defaults>other,platform-agent !use_pty\n\n" + rule, v1915, false},
		{"global off", "Matching Defaults entries for dev on host:\n    env_reset, !use_pty\n\n" + rule, v1915, false},
		{"new sudo, nothing set", rule, v1915, true},
		{"old sudo, nothing set", rule, v198, false},
		{"old sudo, global on", global + rule, v198, true},
		{"use_pty in a command line is ignored", "User dev may run:\n    (ALL) /bin/use_pty\n", v198, false},
	}
	for _, c := range cases {
		if got := sudoUsesPty(c.list, c.ver, "platform-agent"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
