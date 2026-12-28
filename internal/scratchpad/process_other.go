//go:build !linux

package scratchpad

import (
	"context"
	"time"
)

func supportedPlatform() bool { return false }

func (c Cleaner) inUse(context.Context, string, string) ([]int, error) {
	return nil, ErrUnsupported
}

func (c Cleaner) inUseSince(context.Context, string, string, time.Time) ([]int, error) {
	return nil, ErrUnsupported
}
