package health

import (
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// msgRunCommand is the fix of a finding whose remedy is a command it quotes.
var msgRunCommand = i18n.Define("server.health.fix.runCommand", "Run this command",
	"Settings › Health: a fix that is a command, shown beside this text with a copy button.")

// Line is one line of doctor's text that a probe reports as its finding:
// its status and the message that words it, so a check made from it can
// carry the message too.
type Line struct {
	Status Status
	Msg    i18n.Message
	Args   i18n.Args
}

// String is the line as doctor prints it: the status column, then the text.
func (l Line) String() string { return Prefix(l.Status) + l.Msg.Text(l.Args) }

// Say is the line's text without the status, and its message.
func (l Line) Say() (string, *i18n.Msg) { return l.Msg.Say(l.Args) }

// RunCommand is the fix of a finding that quotes the command to run.
func RunCommand(command string) *Fix {
	return NewFix(msgRunCommand, nil).WithCommand(command)
}

var quoted = regexp.MustCompile("`([^`\n]+)`")

// QuotedCommand returns the first backtick-quoted text in s.
func QuotedCommand(s string) string {
	if m := quoted.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}
