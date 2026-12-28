//go:build ignore

// gen.go refreshes models.json, the price snapshot built into the binary,
// from models.dev. Run it with `make pricing` (go generate ./internal/pricing).
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"deltaagent.app/delta-agent/internal/pricing"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t, err := pricing.Fetch(ctx, nil, pricing.DefaultURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	data, err := t.Marshal()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile("models.json", append(data, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("models.json: %d priced models, %d bytes\n", t.Len(), len(data)+1)
}
