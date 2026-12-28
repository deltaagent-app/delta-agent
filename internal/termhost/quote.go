package termhost

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// safeWordRE matches words every common shell reads literally.
var safeWordRE = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// commandLine renders argv as one line for the given shell to run. Like
// herdr's agent.start it is typed at the shell's prompt, so the user's shell
// setup (PATH, version managers) applies to the agent.
func commandLine(shell string, argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = quoteWord(shell, a)
	}
	return strings.Join(words, " ")
}

// quoteWord quotes one word. Single quotes keep everything literal in POSIX
// shells; fish additionally treats a backslash before a quote or another
// backslash as an escape inside them.
func quoteWord(shell, w string) string {
	if w != "" && safeWordRE.MatchString(w) {
		return w
	}
	if filepath.Base(shell) == "fish" {
		w = strings.ReplaceAll(w, `\`, `\\`)
		return "'" + strings.ReplaceAll(w, `'`, `\'`) + "'"
	}
	return "'" + strings.ReplaceAll(w, `'`, `'\''`) + "'"
}

// notifyDesktop is a courtesy and never fails a request. Pass both
// strings as data, outside the AppleScript source.
func notifyDesktop(title, body string) {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("/usr/bin/osascript", "-", title, body)
		cmd.Stdin = strings.NewReader(`on run argv
 display notification (item 2 of argv) with title (item 1 of argv)
end run`)
	} else {
		bin, err := exec.LookPath("notify-send")
		if err != nil {
			return
		}
		args := []string{"--app-name=Delta Agent", "--", title}
		if body != "" {
			args = append(args, body)
		}
		cmd = exec.Command(bin, args...)
	}
	if err := cmd.Start(); err != nil {
		return
	}
	go func() { _ = cmd.Wait() }()
}
