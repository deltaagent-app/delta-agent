package orchestrator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/store"
)

// RunTokenPrefix marks a run's own API credential. The API treats any
// presented token with this prefix as an agent's, valid or not, so a stale or
// forged run token can never pass for the operator's.
const RunTokenPrefix = "plt_run_"

// runTokenBytes is the random part of a run token.
const runTokenBytes = 32

// IsRunToken reports whether a presented credential has the run-token shape.
func IsRunToken(token string) bool { return strings.HasPrefix(token, RunTokenPrefix) }

// hashRunToken is what the run row stores: hex SHA-256 of the whole token.
func hashRunToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newRunToken returns a fresh random run token.
func newRunToken() (string, error) {
	buf := make([]byte, runTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate run token: %w", err)
	}
	return RunTokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// issueRunToken gives a run its own API credential and stores its hash. The
// plaintext goes only into the agent's environment and is never persisted.
func (o *Orchestrator) issueRunToken(ctx context.Context, runID string) (string, error) {
	token, err := newRunToken()
	if err != nil {
		return "", err
	}
	if err := o.st.SetRunAPITokenHash(ctx, runID, hashRunToken(token)); err != nil {
		return "", fmt.Errorf("store run token: %w", err)
	}
	return token, nil
}

// RunTokenTask resolves a run token to the task it was issued for. ok is false
// for a malformed or unknown token and for a run that has ended. Only a store
// failure other than not-found is returned as an error.
func (o *Orchestrator) RunTokenTask(ctx context.Context, token string) (taskID string, ok bool, err error) {
	if !IsRunToken(token) || len(token) == len(RunTokenPrefix) {
		return "", false, nil
	}
	run, err := o.st.LiveRunByAPITokenHash(ctx, hashRunToken(token))
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return run.TaskID, true, nil
}
