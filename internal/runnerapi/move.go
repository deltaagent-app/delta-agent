package runnerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/tunnel"
)

// Moving a task to another machine: the machine it leaves writes
// its branch and uncommitted changes as a git bundle, the server carries the
// bundle across, and the machine it moves to checks the branch out in a new
// worktree. A runner that serves these says so with tunnel.FeatureMove.
// The bundle travels as the raw body of a request or answer, never as JSON,
// with the operation's own fields in the MoveHeader header.

// Paths of the move operations.
const (
	PathMoveCheck  = "/v1/move/check"
	PathMoveBundle = "/v1/move/bundle"
	PathMoveImport = "/v1/move/import"
	PathMoveRemove = "/v1/move/remove"
)

// MoveHeader carries a bundle request's or answer's JSON fields.
const MoveHeader = "Platform-Move"

// MoveCheckRequest asks which of Commits the repository at Repo has.
type MoveCheckRequest struct {
	Repo    string   `json:"repo"`
	Commits []string `json:"commits"`
}

// MoveCheckResponse lists the commits the repository has.
type MoveCheckResponse struct {
	Have []string `json:"have"`
}

// MoveBundleRequest asks the machine a task leaves for a bundle of its
// branch and checkout (worktree.BundleRequest).
type MoveBundleRequest struct {
	Path    string   `json:"path"`
	Repo    string   `json:"repo,omitempty"`
	Branch  string   `json:"branch"`
	Exclude []string `json:"exclude,omitempty"`
	Label   string   `json:"label,omitempty"`
}

// MoveBundled is worktree.Bundled on the wire: the MoveHeader of a bundle's
// answer, whose body is the bundle (none when Empty).
type MoveBundled struct {
	Repo       string `json:"repo"`
	Head       string `json:"head"`
	Commits    int    `json:"commits"`
	Changes    string `json:"changes,omitempty"`
	ChangesRef string `json:"changes_ref,omitempty"`
	Checkout   bool   `json:"checkout"`
	Empty      bool   `json:"empty,omitempty"`
}

// MoveImportRequest is the MoveHeader of an import, whose body is the
// bundle (empty when the receiver has everything): check the moved branch
// out in the task's worktree in Repo (worktree.Incoming).
type MoveImportRequest struct {
	Repo       string `json:"repo"`
	TaskID     string `json:"task_id"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	BranchRef  string `json:"branch_ref,omitempty"`
	Base       string `json:"base,omitempty"`
	Changes    string `json:"changes,omitempty"`
	ChangesRef string `json:"changes_ref,omitempty"`
}

// MoveRemoveRequest removes the checkout a task left, once its move is
// recorded, if it is still on Head with exactly the moved Changes
// (worktree.Manager.RemoveMoved). The branch is kept.
type MoveRemoveRequest struct {
	Repo    string `json:"repo"`
	Path    string `json:"path"`
	Head    string `json:"head"`
	Changes string `json:"changes,omitempty"`
}

// Download posts req as JSON to path and copies the answer's body into w.
// It returns the answer's MoveHeader decoded into meta. A runner's refusal
// is an *Error, as with Call.
func (c Client) Download(ctx context.Context, path string, req, meta any, w io.Writer) (int64, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return 0, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel.BaseURL+path, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hresp, err := c.HTTP.Do(hreq)
	if err != nil {
		return 0, err
	}
	defer hresp.Body.Close()
	if hresp.StatusCode/100 != 2 {
		return 0, readError(hresp)
	}
	if err := decodeMoveHeader(hresp.Header, meta); err != nil {
		return 0, fmt.Errorf("runner %s: %w", path, err)
	}
	n, err := io.Copy(w, hresp.Body)
	if err != nil {
		return n, fmt.Errorf("runner %s: read the answer: %w", path, err)
	}
	return n, nil
}

// Upload posts body to path with meta as its MoveHeader and decodes the
// JSON answer into resp. size is the body's length (-1 when unknown).
func (c Client) Upload(ctx context.Context, path string, meta any, body io.Reader, size int64, resp any) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if body == nil {
		body, size = http.NoBody, 0
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel.BaseURL+path, body)
	if err != nil {
		return err
	}
	hreq.ContentLength = size
	hreq.Header.Set("Content-Type", "application/octet-stream")
	hreq.Header.Set(MoveHeader, string(data))
	hresp, err := c.HTTP.Do(hreq)
	if err != nil {
		return err
	}
	defer hresp.Body.Close()
	if hresp.StatusCode/100 != 2 {
		return readError(hresp)
	}
	if resp == nil {
		_, _ = io.Copy(io.Discard, hresp.Body)
		return nil
	}
	if err := json.NewDecoder(hresp.Body).Decode(resp); err != nil {
		return fmt.Errorf("runner %s: decode answer: %w", path, err)
	}
	return nil
}

// WriteMoveHeader sets an answer's MoveHeader to v.
func WriteMoveHeader(w http.ResponseWriter, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set(MoveHeader, string(data))
	return nil
}

// DecodeMoveHeader reads a request's MoveHeader into v, answering 400
// itself when it cannot.
func DecodeMoveHeader(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := decodeMoveHeader(r.Header, v); err != nil {
		WriteError(w, http.StatusBadRequest, CodeInvalid, err.Error())
		return false
	}
	return true
}

func decodeMoveHeader(h http.Header, v any) error {
	raw := h.Get(MoveHeader)
	if raw == "" {
		return fmt.Errorf("the %s header is missing", MoveHeader)
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("decode the %s header: %w", MoveHeader, err)
	}
	return nil
}

// readError is a non-2xx answer as an *Error.
func readError(hresp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(hresp.Body, 64<<10))
	var payload struct {
		Error Error `json:"error"`
	}
	if json.Unmarshal(data, &payload) == nil && (payload.Error.Code != "" || payload.Error.Message != "") {
		payload.Error.Status = hresp.StatusCode
		return &payload.Error
	}
	return &Error{Status: hresp.StatusCode, Message: strings.TrimSpace(string(data))}
}
