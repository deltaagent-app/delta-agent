package herdr

import (
	"errors"
	"fmt"
)

// ErrClosed is returned by calls made after the client has been closed, and by
// pending calls that are failed when the client closes.
var ErrClosed = errors.New("herdr: client closed")

// APIError is an error frame returned by the Herdr server.
//
// Code is the machine-readable error code (for example "not_found",
// "agent_blocked", "agent_not_ready" or "agent_prompt_stalled"); Message is the
// human-readable explanation supplied by the server.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements the error interface.
func (e *APIError) Error() string {
	if e == nil {
		return "herdr: <nil> API error"
	}
	switch {
	case e.Code == "" && e.Message == "":
		return "herdr: API error"
	case e.Code == "":
		return "herdr: " + e.Message
	case e.Message == "":
		return "herdr: " + e.Code
	default:
		return fmt.Sprintf("herdr: %s: %s", e.Code, e.Message)
	}
}

// IsCode reports whether err is or wraps an *APIError with the given code.
func IsCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}
