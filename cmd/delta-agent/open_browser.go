package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf16"

	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/config"
)

// The first start opens its sign-in link in the person's browser, where the
// setup wizard follows. The link's one-time code is then in the opener's
// arguments, so it is only opened on the desktop of the person at the
// terminal: never over SSH, from a service or from a task's pane.

// browserUpWait bounds how long the opener waits for the server to answer.
const browserUpWait = 15 * time.Second

// desktop is what decides whether and how a link can be opened here.
type desktop struct {
	goos     string
	wsl      bool
	terminal bool // a person started this from a terminal
	task     bool // started from a task's pane
	getenv   func(string) string
	look     func(string) (string, error)
}

func thisDesktop(ctx context.Context) desktop {
	return desktop{
		goos: hostOS, wsl: bugreport.HostDetails(ctx).WSL,
		terminal: isTTY(int(os.Stdin.Fd())) && isTTY(int(os.Stderr.Fd())),
		task:     startedInTask, getenv: os.Getenv, look: exec.LookPath,
	}
}

// windowsPowerShell is where WSL mounts it when Windows' PATH is not passed on.
const windowsPowerShell = "/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"

// opener is the command that opens link in the person's browser, or nil where
// there is none to open.
func (d desktop) opener(link string) []string {
	if !d.terminal || d.task || d.getenv("SSH_CONNECTION") != "" || d.getenv("SSH_TTY") != "" {
		return nil
	}
	find := func(names ...string) string {
		for _, name := range names {
			if path, err := d.look(name); err == nil {
				return path
			}
		}
		return ""
	}
	switch {
	case d.goos == "darwin":
		if path := find("open"); path != "" {
			return []string{path, link}
		}
	case d.goos != "linux":
	case d.wsl:
		if path := find("powershell.exe", windowsPowerShell); path != "" {
			return []string{path, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePowerShell(windowsOpenScript(link))}
		}
	case d.getenv("DISPLAY") != "" || d.getenv("WAYLAND_DISPLAY") != "":
		if path := find("xdg-open"); path != "" {
			return []string{path, link}
		}
	}
	return nil
}

// windowsOpenScript opens link in Windows' default browser. WSL forwards a
// new listener to Windows a moment after it opens, so it first waits, for up
// to ten seconds, until Windows reaches the server.
func windowsOpenScript(link string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	wait := ""
	if u, err := url.Parse(link); err == nil && u.Port() != "" {
		wait = fmt.Sprintf("for ($i = 0; $i -lt 40; $i++) { try { (New-Object Net.Sockets.TcpClient(%s, %s)).Close(); break } catch { Start-Sleep -Milliseconds 250 } }; ",
			quote(u.Hostname()), u.Port())
	}
	return wait + "Start-Process " + quote(link)
}

// encodePowerShell is script as -EncodedCommand takes it, which no shell on
// the way can change: base64 of UTF-16LE.
func encodePowerShell(script string) string {
	var raw []byte
	for _, unit := range utf16.Encode([]rune(script)) {
		raw = binary.LittleEndian.AppendUint16(raw, unit)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// startOpener starts argv apart from this terminal, so that Ctrl-C on the
// server does not close a browser it started.
func startOpener(argv []string) error {
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...)
	childproc.Bound(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// openSignIn opens link once the server of cfg answers, and says so on out.
// Whatever goes wrong only leaves the printed link to open by hand.
func openSignIn(ctx context.Context, out io.Writer, cfg config.Config, argv []string) {
	ctx, cancel := context.WithTimeout(ctx, browserUpWait)
	defer cancel()
	for {
		if db, _ := platformHealth(ctx, cfg.Server.Addr); db != "" && sameFile(db, cfg.Server.DB) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	if startOpener(argv) == nil {
		fmt.Fprint(out, openedNote)
	}
}

const openedNote = "Opening the link in your browser, where setup starts. If nothing opens, open it yourself.\n"
