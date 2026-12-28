package termhost

// methodRetire is Delta Agent's own request, not herdr's: end a host that runs
// nothing, so the server can start one from its current binary.
const methodRetire = "host.retire"

// retire answers host.retire. It succeeds only while the host has no
// workspace and none is being created, and from then on refuses new ones, so
// it can never end an agent. Run stops serving once the answer is written.
func (h *Host) retire() (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errorf("shutting_down", "host is shutting down")
	}
	if n := len(h.workspaces) + h.creating; n > 0 {
		return nil, errorf("busy", "the host runs %d workspace(s)", n)
	}
	h.retiring = true
	h.log.Info("terminal host retiring: it runs no workspace and the server asked for a fresh host")
	return map[string]any{"type": "ok"}, nil
}

// Retired is closed once a successful host.retire has been answered.
func (h *Host) Retired() <-chan struct{} { return h.retired }
