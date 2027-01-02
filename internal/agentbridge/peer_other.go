//go:build !linux

package agentbridge

import "net"

// checkPeer relies on the socket's private directory: only Linux tells who
// connects without cgo.
func checkPeer(net.Conn) error { return nil }
