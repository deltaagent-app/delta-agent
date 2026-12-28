//go:build !unix

package main

import (
	"errors"
	"os"
)

// The server runs on Linux and macOS (on Windows, inside WSL 2). These keep
// the binary building on other systems.

func terminate(int) error { return errors.ErrUnsupported }

func processAlive(int) bool { return false }

func sameDevice(os.FileInfo, os.FileInfo) bool { return false }

func isMountPoint(string) bool { return false }
