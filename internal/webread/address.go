package webread

import (
	"net"
	"net/netip"
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, p := range list {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

var (
	// notPublic4 is the IPv4 space that is not the public internet: this
	// host, private and shared (100.64.0.0/10, which overlay networks use
	// too), link-local, protocol, documentation and benchmark ranges,
	// multicast and reserved space with broadcast.
	notPublic4 = prefixes("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4")
	// global6 is all of IPv6 that is routed publicly; notPublic6 are the
	// parts of it that are not, or that embed an IPv4 address (Teredo, 6to4).
	global6    = netip.MustParsePrefix("2000::/3")
	notPublic6 = prefixes("2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20")
	// nat64 embeds an IPv4 address, which decides.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

// public reports whether a is an address on the public internet and on none
// of the networks this machine is part of: a home network's IPv6 addresses
// are public ones.
func public(a netip.Addr, local []netip.Prefix) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	if nat64.Contains(a) {
		b := a.As16()
		a = netip.AddrFrom4([4]byte(b[12:]))
	}
	blocked := notPublic4
	if a.Is6() {
		if !global6.Contains(a) {
			return false
		}
		blocked = notPublic6
	}
	for _, list := range [][]netip.Prefix{blocked, local} {
		for _, p := range list {
			if p.Contains(a) {
				return false
			}
		}
	}
	return true
}

// interfacePrefixes are the networks of this machine's interfaces. When they
// cannot be listed every address counts as one of them, so nothing is read.
func interfacePrefixes() []netip.Prefix {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return prefixes("0.0.0.0/0", "::/0")
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()).Masked())
		}
	}
	return out
}
