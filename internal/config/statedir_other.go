//go:build !unix

package config

import "os"

func ownedByMe(os.FileInfo) bool { return false }

func sameDevice(a, b os.FileInfo) bool { return true }
