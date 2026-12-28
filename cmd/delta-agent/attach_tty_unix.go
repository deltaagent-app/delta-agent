//go:build linux || darwin

package main

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

type ttyState struct {
	fd    int
	saved *term.State
}

func isTTY(fd int) bool { return term.IsTerminal(fd) }

// makeRaw passes control keys to the attached agent as bytes.
func makeRaw(fd int) (*ttyState, error) {
	saved, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	return &ttyState{fd: fd, saved: saved}, nil
}

func (s *ttyState) restore() error { return term.Restore(s.fd, s.saved) }

func terminalSize(fd int) (rows, cols int, err error) {
	cols, rows, err = term.GetSize(fd)
	return rows, cols, err
}

func notifyResize(c chan<- os.Signal) { signal.Notify(c, syscall.SIGWINCH) }
