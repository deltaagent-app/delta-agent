package egress

import (
	"fmt"
	"net/netip"
	"strings"
)

// Addresses in a sandbox (NewSandboxPolicy). A name says nothing about where
// it leads: anyone can point a public name at 192.168.1.1. So the gateway
// sorts each address a name resolved to, and connects to those same addresses.

// addrClass is how far an address may be reached from a sandbox.
type addrClass int

const (
	// addrPublic is on the internet.
	addrPublic addrClass = iota
	// addrPrivate is on a private network: reached only through a host that
	// was listed.
	addrPrivate
	// addrOwn is this machine: reached only when its address, or localhost,
	// was listed itself.
	addrOwn
	// addrNever is never reached, listed or not: link-local and cloud
	// metadata, multicast, and forms that hide another address.
	addrNever
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

var (
	// neverNets are refused whatever is listed.
	neverNets = prefixes(
		"0.0.0.0/8",      // this network
		"169.254.0.0/16", // link-local, cloud metadata
		"192.0.0.192/32", // Oracle Cloud's metadata
		"224.0.0.0/4",    // multicast
		"240.0.0.0/4",    // reserved, broadcast
		// Metadata and platform services outside the link-local range.
		"100.100.100.200/32", // Alibaba Cloud
		"168.63.129.16/32",   // Azure
		"fd00:ec2::/32",      // AWS
		"fd20:ce::/32",       // Google Cloud
		"fe80::/10",          // link-local
		"fec0::/10",          // site-local, deprecated
		"ff00::/8",           // multicast
		// Forms that carry an IPv4 address. Plain NAT64 is unwrapped in
		// classify; these have a prefix length or a relay of their own.
		"::/96",          // IPv4-compatible; :: and ::1 are seen to first
		"64:ff9b:1::/48", // NAT64 for local use
		"2001::/32",      // Teredo
		"2002::/16",      // 6to4
	)
	// privateNets are somebody's own network, or no network at all.
	privateNets = prefixes(
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // protocol assignments
		"192.0.2.0/24",    // documentation, as the next two
		"198.51.100.0/24", //
		"203.0.113.0/24",  //
		"192.88.99.0/24",  // 6to4 relays, retired
		"198.18.0.0/15",   // benchmarking
		"fc00::/7",        // unique local
		"2001:db8::/32",   // documentation, as the next one
		"3fff::/20",       //
	)
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	globalIPv6 = netip.MustParsePrefix("2000::/3")
)

func inAny(nets []netip.Prefix, a netip.Addr) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// classify sorts one address. own are this machine's interface addresses. An
// IPv4-mapped address is the IPv4 address it holds.
func classify(a netip.Addr, own map[netip.Addr]bool) addrClass {
	if !a.IsValid() {
		return addrNever
	}
	a = a.Unmap().WithZone("")
	if a.IsLoopback() {
		return addrOwn
	}
	if nat64.Contains(a) {
		// A translator connects to the address inside. A public one is how
		// a machine with IPv6 only reaches IPv4; anything else would be a
		// way round the rules below.
		b := a.As16()
		if classify(netip.AddrFrom4([4]byte(b[12:])), own) == addrPublic {
			return addrPublic
		}
		return addrNever
	}
	switch {
	case inAny(neverNets, a):
		return addrNever
	case own[a]:
		return addrOwn
	case inAny(privateNets, a):
		return addrPrivate
	case a.Is6() && !globalIPv6.Contains(a):
		return addrNever
	}
	return addrPublic
}

// NewSandboxPolicy is the policy of a sandboxed run. open lets it reach every
// public host on every port; otherwise it reaches only hosts of builtin and
// listed. builtin are names this build or an agent's maker chose, and never
// lead to a private address. listed are what a person listed:
//
//   - a name or an address opens its port (80 and 443 without one) wherever
//     it leads on the internet or a private network;
//   - a wildcard opens public addresses only: it names no host;
//   - this machine is opened by its address or by localhost, not by a name
//     that leads to it;
//   - the never-reached addresses stay refused.
func NewSandboxPolicy(open bool, builtin, listed []Rule) *Policy {
	p := NewPolicy(append(append([]Rule{}, builtin...), listed...)...)
	p.sandbox, p.any = true, open
	p.listed = append([]Rule{}, listed...)
	return p
}

// matches reports whether the rule is about host, in normal form, on port.
func (r Rule) matches(host string, port int) bool {
	if r.Port == 0 {
		if port != 80 && port != 443 {
			return false
		}
	} else if r.Port != port {
		return false
	}
	if r.Wildcard {
		return strings.HasSuffix(host, "."+r.Host)
	}
	return host == r.Host
}

// Covers reports whether everything o opens is opened by r too.
func (r Rule) Covers(o Rule) bool {
	if r.Port != o.Port && !(r.Port == 0 && (o.Port == 80 || o.Port == 443)) {
		return false
	}
	if r.Wildcard {
		// An exact name also opens a private address, which r does not.
		return o.Wildcard && (o.Host == r.Host || strings.HasSuffix(o.Host, "."+r.Host))
	}
	return !o.Wildcard && r.Host == o.Host
}

// listedExactly reports whether a person listed host itself, not a wildcard
// it falls under.
func (p *Policy) listedExactly(host string, port int) bool {
	for _, r := range p.listed {
		if !r.Wildcard && r.matches(host, port) {
			return true
		}
	}
	return false
}

// reach keeps the addresses of host that a sandbox may connect to on port,
// IPv4 first, or says why none is left.
func (g *Gateway) reach(host string, port int, addrs []netip.Addr) ([]netip.Addr, string) {
	host = normalizeHost(host)
	_, private := g.Policy.openedLater(host, port)
	return g.reachable(host, port, addrs, private || g.Policy.listedExactly(host, port))
}

// reachable is reach for host in normal form, listed by a person or not.
func (g *Gateway) reachable(host string, port int, addrs []netip.Addr, listed bool) ([]netip.Addr, string) {
	own := g.localAddrs()
	_, err := netip.ParseAddr(host)
	literal := err == nil || host == "localhost"
	var v4, v6 []netip.Addr
	worst := addrPublic
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		class := classify(a, own)
		ok := class == addrPublic ||
			class == addrPrivate && listed ||
			class == addrOwn && listed && literal && !g.reserved(port)
		if !ok {
			worst = max(worst, class)
			continue
		}
		if a.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	if out := append(v4, v6...); len(out) > 0 {
		return out, ""
	}
	switch worst {
	case addrPrivate:
		return nil, "it is on a private network, which a task reaches only through a host listed for it, with its port"
	case addrOwn:
		if g.reserved(port) {
			return nil, "it is Delta Agent itself, which a task reaches only through its own API address"
		}
		return nil, "it is the machine the task runs on, which a task reaches only when that address is listed, with its port"
	case addrNever:
		return nil, "it leads to an address no task may reach, such as link-local or cloud metadata"
	}
	return nil, fmt.Sprintf("%s has no address", host)
}

// reserved reports whether port is one of Delta Agent's own on this machine.
func (g *Gateway) reserved(port int) bool {
	for _, p := range g.Reserved {
		if p == port {
			return true
		}
	}
	return false
}
