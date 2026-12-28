package scratchpad

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// A separate agent user's scratchpads live in its own owner-only
// /tmp/claude-<uid> tree, and only that user can inspect its processes'
// working directories, open files and mappings. The server therefore runs the
// audit and removal as the agent user (`delta-agent scratchpad-clean`, started
// through the agent sudo rule) and exchanges one RemoteRequest and one
// RemoteResult as JSON over stdin and stdout. The reference scan stays with
// the server, because the agent user cannot read the project's checkout.

// maxRemoteMessage bounds what either side reads.
const maxRemoteMessage = 64 << 10

// RemoteRequest asks the agent-side cleaner for one session. Path is the
// directory the server derived for the agent's uid; the agent side refuses
// when its own derivation differs, so the reference verdict always concerns
// the directory it removes.
type RemoteRequest struct {
	Workdir    string    `json:"workdir"`
	SessionID  string    `json:"session_id"`
	FirstRunAt time.Time `json:"first_run_at,omitzero"`
	Path       string    `json:"path"`
	// Referenced and ReferenceError carry the server's reference scan. Either
	// keeps an existing scratchpad; a missing one is still reported missing.
	Referenced     bool   `json:"referenced,omitempty"`
	ReferenceError string `json:"reference_error,omitempty"`
}

// RemoteResult is Result on the wire.
type RemoteResult struct {
	Status     Status `json:"status"`
	Path       string `json:"path,omitempty"`
	BytesFreed int64  `json:"bytes_freed,omitempty"`
	Processes  []int  `json:"processes,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Result converts the wire form back.
func (r RemoteResult) Result() Result {
	res := Result{Status: r.Status, Path: r.Path, BytesFreed: r.BytesFreed, Processes: r.Processes}
	if r.Error != "" {
		res.Err = errors.New(r.Error)
	}
	switch r.Status {
	case StatusCleaned, StatusMissing, StatusInUse, StatusUnsupported, StatusError:
	default:
		res.Status = StatusError
		if res.Err == nil {
			res.Err = fmt.Errorf("agent-side scratchpad cleanup returned status %q", r.Status)
		}
	}
	return res
}

// CleanRemote runs the agent side of one request with c, whose UID is the
// agent user's own.
func (c Cleaner) CleanRemote(ctx context.Context, req RemoteRequest) Result {
	if !supportedPlatform() {
		return Result{Status: StatusUnsupported, Err: ErrUnsupported}
	}
	dir, err := c.directory(req.Workdir, req.SessionID)
	if err != nil {
		return Result{Path: dir, Status: StatusError, Err: err}
	}
	if dir != req.Path {
		return Result{Path: req.Path, Status: StatusError,
			Err: fmt.Errorf("agent user derives scratchpad %s, server expected %s", dir, req.Path)}
	}
	references := func(context.Context) (bool, error) {
		if req.ReferenceError != "" {
			return false, errors.New(req.ReferenceError)
		}
		return req.Referenced, nil
	}
	result, _ := c.clean(ctx, dir, Request{
		Workdir: req.Workdir, SessionID: req.SessionID, FirstRunAt: req.FirstRunAt,
	}, references)
	return result
}

// ServeRemote reads one RemoteRequest from r, cleans it with c and writes the
// RemoteResult to w.
func (c Cleaner) ServeRemote(ctx context.Context, r io.Reader, w io.Writer) error {
	var req RemoteRequest
	if err := json.NewDecoder(io.LimitReader(r, maxRemoteMessage)).Decode(&req); err != nil {
		return fmt.Errorf("read scratchpad request: %w", err)
	}
	res := c.CleanRemote(ctx, req)
	out := RemoteResult{
		Status: res.Status, Path: res.Path, BytesFreed: res.BytesFreed, Processes: res.Processes,
	}
	if res.Err != nil {
		out.Error = res.Err.Error()
	}
	return json.NewEncoder(w).Encode(out)
}

// DecodeRemoteResult parses the agent side's reply.
func DecodeRemoteResult(data []byte) (Result, error) {
	if len(data) > maxRemoteMessage {
		return Result{}, errors.New("agent-side scratchpad reply is too large")
	}
	var out RemoteResult
	if err := json.Unmarshal(data, &out); err != nil {
		return Result{}, fmt.Errorf("read agent-side scratchpad reply: %w", err)
	}
	return out.Result(), nil
}
