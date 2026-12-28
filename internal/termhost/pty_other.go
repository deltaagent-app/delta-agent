//go:build !linux && !darwin

package termhost

import (
	"os"
	"os/exec"
	"syscall"
)

// supported reports whether this platform can host panes.
const supported = false

func openPTY() (*os.File, string, error)           { return nil, "", ErrUnsupported }
func setWinsize(*os.File, int, int) error          { return ErrUnsupported }
func (*pane) foregroundPgrp() (int, error)         { return 0, ErrUnsupported }
func startOnPTY(*exec.Cmd, string, int, int) error { return ErrUnsupported }
func signalGroup(int, syscall.Signal) error        { return ErrUnsupported }
func groupAlive(int) bool                          { return false }
func processesInGroup(int) ([]processEntry, error) { return nil, ErrUnsupported }
