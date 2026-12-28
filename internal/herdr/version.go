package herdr

import (
	"errors"
	"fmt"
)

// The herdr releases this client works with. docs/notes/herdr.md ("Versions
// and protocols") records what they were checked against.
//
// herdr's protocol number versions its binary terminal protocol; the JSON
// socket API this client speaks only gains fields and methods between
// numbers, and herdr asks its clients to ignore unknown fields and to treat
// a missing method as an ordinary error. A herdr newer than the verified one
// is therefore used, with a warning in doctor, instead of refused: otherwise
// one `herdr update` would strand every running agent.
const (
	// MinProtocol is the oldest protocol accepted.
	MinProtocol = 22
	// VerifiedProtocol is the newest protocol Delta Agent was run against.
	VerifiedProtocol = 22
	// MinVersion is the oldest release that speaks MinProtocol.
	MinVersion = "0.9.0"
	// VerifiedVersion is the newest release Delta Agent was run against.
	VerifiedVersion = "0.9.5"
	// InstallURL is where herdr documents how to install and update it.
	InstallURL = "https://herdr.dev/tui/docs/install/"
)

// ProtocolError reports a server whose protocol this client does not accept.
type ProtocolError struct {
	// Version and Protocol are what the server reported.
	Version  string
	Protocol int
	// Want is the protocol the client needs; with Newer also any later one.
	Want  int
	Newer bool
}

func (e *ProtocolError) Error() string {
	want := fmt.Sprintf("protocol %d", e.Want)
	if e.Newer {
		want += " or later"
	}
	return fmt.Sprintf("herdr: protocol mismatch: server reports protocol %d (version %s), client expects %s",
		e.Protocol, e.Version, want)
}

// BinaryError reports a server executable that could not be found to start
// the session with.
type BinaryError struct {
	Binary string
	Err    error
}

func (e *BinaryError) Error() string {
	return fmt.Sprintf("herdr: find binary %q: %v", e.Binary, e.Err)
}

func (e *BinaryError) Unwrap() error { return e.Err }

// checkProtocol returns a *ProtocolError when cfg does not accept the
// server's protocol.
func (cfg Config) checkProtocol(pong *Pong) error {
	if cfg.Protocol <= 0 || pong.Protocol == cfg.Protocol || (cfg.AcceptNewer && pong.Protocol > cfg.Protocol) {
		return nil
	}
	return &ProtocolError{Version: pong.Version, Protocol: pong.Protocol, Want: cfg.Protocol, Newer: cfg.AcceptNewer}
}

// AsProtocolError finds a *ProtocolError in err's chain.
func AsProtocolError(err error) (*ProtocolError, bool) {
	var p *ProtocolError
	ok := errors.As(err, &p)
	return p, ok
}
