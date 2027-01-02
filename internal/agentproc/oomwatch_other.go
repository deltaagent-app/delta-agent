//go:build !linux

package agentproc

import (
	"context"
	"errors"
)

func watchCounts(context.Context, string, func(map[string]int64)) error {
	return errors.New("only Linux has cgroups")
}
