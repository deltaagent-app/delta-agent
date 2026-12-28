package health

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os/exec"
	"strings"
	"syscall"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The hints Explain gives, by what went wrong. The API sends one as the
// error's hint (and hint_msg), and the panel words it in its language.
var (
	hintHerdrMissing = i18n.Define("server.hint.herdrMissing",
		"herdr is not installed, or not on the server's PATH. Install herdr 0.9 or later (https://herdr.dev), "+
			"or switch to the built-in terminal host under Settings › Runtime.",
		"Explains an error. Settings › Runtime is a place in the panel.")
	hintProtocol = i18n.Define("server.hint.protocol",
		"The runtime speaks another protocol version than this Delta Agent build. "+
			"Update herdr to 0.9 or later, or restart the terminal host once no task runs; Settings › Health shows both versions.",
		"Explains an error. herdr and the terminal host are the programs agents run in.")
	hintNotFound = i18n.Define("server.hint.notFound",
		"A program Delta Agent runs was not found on the server's PATH. "+
			"Settings › Health lists the tools Delta Agent needs and how to install each.",
		"Explains an error.")
	hintDiskFull = i18n.Define("server.hint.diskFull",
		"The disk is full. Free some space (Settings › Health shows the data directory's disk), then try again.",
		"Explains an error.")
	hintDatabaseBusy = i18n.Define("server.hint.databaseBusy",
		"The database was busy: another process held a lock on it. Try again in a moment; "+
			"if it keeps happening, check that no other tool writes the database.",
		"Explains an error.")
	hintPermission = i18n.Define("server.hint.permission",
		"Delta Agent was refused access to a file, folder or socket (permission denied). "+
			"Check that the server's user owns it; the details name the path.",
		"Explains an error. The details are the raw error, shown below the hint.")
	hintRuntimeUnreachable = i18n.Define("server.hint.runtimeUnreachable",
		"Delta Agent cannot reach its runtime (herdr or the built-in terminal host). Running agents keep "+
			"working; actions on them wait until it answers again. Settings › Health shows what is wrong.",
		"Explains an error.")
	hintTimeout = i18n.Define("server.hint.timeout",
		"The operation took too long and was given up. Try again; if it keeps timing out, "+
			"Settings › Health checks the runtime and the tools Delta Agent waits on.",
		"Explains an error.")
	hintCancelled = i18n.Define("server.hint.cancelled",
		"The operation was cancelled before it finished.",
		"Explains an error.")
	hintUnexpected = i18n.Define("server.hint.unexpected",
		"Delta Agent could not finish this because of an unexpected error on the server. "+
			"The details are the server's own words; the server log (Settings › Health › Logs) has the rest.",
		"Explains an internal error. The details are the raw error, shown below the hint, in English.")
)

// Explain says in plain words what a raw error means and what to do about
// it, for errors whose own text is a Go error chain ("herdr: find binary
// \"herdr\": exec: …"). It returns "" when it knows nothing better than the
// error itself. The API sends it as the error's hint, and the page shows the
// raw error under it as details.
func Explain(err error) string {
	m, ok := Explanation(err)
	if !ok {
		return ""
	}
	return m.Text(nil)
}

// Explanation is Explain's message, so the panel can word it: false when
// there is none.
func Explanation(err error) (i18n.Message, bool) {
	if err == nil {
		return i18n.Message{}, false
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "herdr: find binary"):
		return hintHerdrMissing, true
	case strings.Contains(msg, "protocol mismatch"):
		return hintProtocol, true
	case errors.Is(err, exec.ErrNotFound) || strings.Contains(msg, "executable file not found"):
		return hintNotFound, true
	case errors.Is(err, syscall.ENOSPC) || strings.Contains(msg, "no space left on device"):
		return hintDiskFull, true
	case strings.Contains(msg, "database is locked") || strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database table is locked"):
		return hintDatabaseBusy, true
	case errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) ||
		strings.Contains(msg, "permission denied"):
		return hintPermission, true
	case runtimeUnreachable(err, msg):
		return hintRuntimeUnreachable, true
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "timed out") || strings.Contains(msg, "timeout"):
		return hintTimeout, true
	case errors.Is(err, context.Canceled):
		return hintCancelled, true
	}
	return i18n.Message{}, false
}

// runtimeUnreachable reports a socket-level failure to reach a local
// service: herdr, the terminal host or a container engine.
func runtimeUnreachable(err error, msg string) bool {
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	return strings.HasPrefix(msg, "herdr:") && (strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "no such file or directory") || strings.Contains(msg, "closed") ||
		strings.Contains(msg, "not ready") || strings.Contains(msg, "eof"))
}

// HintUnexpected is the hint for an internal error nothing more is known
// of, and HintRuntimeUnreachable for a runtime that does not answer.
var (
	HintUnexpected         = hintUnexpected
	HintRuntimeUnreachable = hintRuntimeUnreachable
)
