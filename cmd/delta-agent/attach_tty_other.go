//go:build !linux && !darwin

package main

import (
	"os"

	"deltaagent.app/delta-agent/internal/termhost"
)

type ttyState struct{}

func isTTY(int) bool                     { return false }
func makeRaw(int) (*ttyState, error)     { return nil, termhost.ErrUnsupported }
func (*ttyState) restore() error         { return nil }
func terminalSize(int) (int, int, error) { return 0, 0, termhost.ErrUnsupported }
func notifyResize(chan<- os.Signal)      {}
