package egress

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func mustRules(t *testing.T, entries ...string) []Rule {
	t.Helper()
	rules, err := ParseRules(entries)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func TestClassify(t *testing.T) {
	own := map[netip.Addr]bool{
		netip.MustParseAddr("192.168.1.5"):     true,
		netip.MustParseAddr("2606:4700::1234"): true,
	}
	for class, list := range map[addrClass][]string{
		addrPublic: {"1.1.1.1", "172.15.255.255", "172.32.0.1", "100.63.255.255", "100.128.0.1",
			"2606:4700::1111", "::ffff:1.1.1.1", "64:ff9b::101:101"},
		addrPrivate: {"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.6", "100.64.0.1", "100.127.255.255",
			"198.18.0.1", "192.0.2.1", "fc00::1", "fd12:3456::1", "::ffff:10.0.0.1", "::ffff:192.168.1.6", "2001:db8::1"},
		addrOwn: {"127.0.0.1", "127.9.9.9", "::1", "::ffff:127.0.0.1", "192.168.1.5", "::ffff:192.168.1.5", "2606:4700::1234"},
		addrNever: {"0.0.0.0", "0.1.2.3", "::", "169.254.169.254", "169.254.1.1", "::ffff:169.254.169.254",
			"100.100.100.200", "168.63.129.16", "192.0.0.192", "fd00:ec2::254", "fd20:ce::254",
			"fe80::1", "fec0::1", "ff02::1", "224.0.0.1", "239.1.1.1", "240.0.0.1", "255.255.255.255",
			// NAT64 of a private, loopback, metadata and own address.
			"64:ff9b::a00:1", "64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::c0a8:105",
			"64:ff9b:1::a00:1", "::10.0.0.1", "::127.0.0.1", "2002:a00:1::1", "2001:0:a00:1::1", "4000::1"},
	} {
		for _, s := range list {
			if got := classify(netip.MustParseAddr(s), own); got != class {
				t.Errorf("classify(%s) = %d, want %d", s, got, class)
			}
		}
	}
	if classify(netip.Addr{}, nil) != addrNever {
		t.Error("the zero address is reachable")
	}
}

// What a sandbox's gateway opens, by policy, name and where the name leads.
func TestSandboxPolicyReach(t *testing.T) {
	target := echoServer(t)
	names := map[string]string{
		"public.test":      "1.1.1.1",
		"sneaky.test":      "192.168.1.9",
		"mapped.test":      "::ffff:10.0.0.9",
		"nat64.test":       "64:ff9b::a00:9",
		"loop.test":        "127.0.0.1",
		"mine.test":        "192.168.1.5",
		"meta.test":        "169.254.169.254",
		"nas.test":         "192.168.1.9",
		"ula.test":         "fd12::9",
		"deep.wild.test":   "10.0.0.9",
		"open.wild.test":   "1.1.1.2",
		"api.model.test":   "10.0.0.7",
		"localhost":        "127.0.0.1",
		"listed-loop.test": "127.0.0.1",
		"listed-meta.test": "169.254.169.254",
	}
	builtin := mustRules(t, "api.model.test")
	listed := mustRules(t, "nas.test", "ula.test:8443", "*.wild.test", "192.168.1.20:5432", "127.0.0.1:5433",
		"localhost:5434", "192.168.1.5:5435", "127.0.0.1:8789", "listed-loop.test", "listed-meta.test",
		"169.254.169.254", "[fd00:ec2::254]:80", "[::ffff:10.1.1.1]:443")
	for _, tc := range []struct {
		dest string
		// open and list: reached in Full auto, and with the list only.
		open, list bool
	}{
		{"public.test:443", true, false},
		{"public.test:22", true, false},
		{"1.1.1.1:443", true, false},
		{"[64:ff9b::101:101]:443", true, false},
		// Nobody listed these, whatever the name says.
		{"sneaky.test:443", false, false},
		{"mapped.test:443", false, false},
		{"nat64.test:443", false, false},
		{"loop.test:443", false, false},
		{"mine.test:443", false, false},
		{"meta.test:80", false, false},
		{"10.0.0.1:443", false, false},
		{"[::ffff:10.0.0.1]:443", false, false},
		{"[fd12::1]:443", false, false},
		{"100.64.0.1:443", false, false},
		// A listed host opens its port on a private network.
		{"nas.test:443", true, true},
		{"nas.test:22", false, false},
		{"ula.test:8443", true, true},
		{"ula.test:443", false, false},
		{"192.168.1.20:5432", true, true},
		{"192.168.1.20:5433", false, false},
		{"10.1.1.1:443", true, true},
		// A wildcard opens the internet only.
		{"open.wild.test:443", true, true},
		{"deep.wild.test:443", false, false},
		// A model host of the build leads to no private address.
		{"api.model.test:443", false, false},
		// This machine, by address or localhost, with the port.
		{"127.0.0.1:5433", true, true},
		{"localhost:5434", true, true},
		{"192.168.1.5:5435", true, true},
		{"127.0.0.1:5434", false, false},
		{"listed-loop.test:443", false, false},
		// Delta Agent itself, and metadata, even when listed.
		{"127.0.0.1:8789", false, false},
		{"169.254.169.254:80", false, false},
		{"listed-meta.test:80", false, false},
		{"[fd00:ec2::254]:80", false, false},
	} {
		for _, open := range []bool{true, false} {
			f := newFixture(t, NewSandboxPolicy(open, builtin, listed), names, target)
			f.gw.Reserved = []int{8789}
			line, _, _ := f.raw(t, "CONNECT "+tc.dest+" HTTP/1.1\r\nHost: "+tc.dest+"\r\n\r\n")
			want := tc.list
			if open {
				want = tc.open
			}
			if got := strings.Contains(line, " 200 "); got != want {
				t.Errorf("open=%v CONNECT %s: %q, want reached=%v", open, tc.dest, line, want)
			}
			if !want && len(f.dialed()) != 0 {
				t.Errorf("open=%v %s: dialled %v", open, tc.dest, f.dialed())
			}
		}
	}
}

// A name whose second answer is a private address never gets there: a tunnel
// connects to what was checked, and a forwarded request checks what it dials.
func TestSandboxPolicyRebinding(t *testing.T) {
	target := echoServer(t)
	for _, first := range []string{"1.1.1.1", "10.0.0.1"} {
		var lookups atomic.Int32
		f := newFixture(t, NewSandboxPolicy(true, nil, nil), nil, target)
		f.gw.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			if lookups.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr(first)}, nil
			}
			return []netip.Addr{netip.MustParseAddr("192.168.1.9")}, nil
		}
		line, _, _ := f.raw(t, "CONNECT rebind.test:443 HTTP/1.1\r\nHost: rebind.test:443\r\n\r\n")
		if public := first == "1.1.1.1"; strings.Contains(line, " 200 ") != public {
			t.Errorf("first answer %s: %q", first, line)
		}
		if lookups.Load() != 1 {
			t.Errorf("a tunnel looked its name up %d times", lookups.Load())
		}
		lookups.Store(0)
		c := f.client()
		tr := c.Transport.(*http.Transport)
		tr.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "gateway"})
		resp, err := c.Get("http://rebind.test/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("a forwarded request followed the second answer: %s", resp.Status)
		}
		for _, d := range f.dialed() {
			if d != "1.1.1.1:443" {
				t.Errorf("dialled %s", d)
			}
		}
	}
}

// Of several answers only the public ones are used.
func TestSandboxPolicyMixedAnswers(t *testing.T) {
	f := newFixture(t, NewSandboxPolicy(true, nil, nil), nil, echoServer(t))
	f.gw.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("2606:4700::1"), netip.MustParseAddr("1.1.1.1")}, nil
	}
	f.raw(t, "CONNECT mixed.test:443 HTTP/1.1\r\nHost: mixed.test:443\r\n\r\n")
	if got := f.dialed(); !slices.Equal(got, []string{"1.1.1.1:443"}) {
		t.Errorf("dialled %v", got)
	}
}

func TestRuleCovers(t *testing.T) {
	for _, tc := range []struct {
		r, o string
		want bool
	}{
		{"a.test", "a.test", true},
		{"a.test", "a.test:443", true},
		{"a.test:443", "a.test", false},
		{"a.test", "a.test:8443", false},
		{"a.test", "b.test", false},
		{"*.a.test", "*.b.a.test", true},
		{"*.b.a.test", "*.a.test", false},
		// The exact name would open a private address.
		{"*.a.test", "b.a.test", false},
		{"a.test", "*.a.test", false},
	} {
		rules := mustRules(t, tc.r, tc.o)
		if got := rules[0].Covers(rules[1]); got != tc.want {
			t.Errorf("%s covers %s = %v", tc.r, tc.o, got)
		}
	}
	if s := fmt.Sprint(NewSandboxPolicy(true, mustRules(t, "a.test"), mustRules(t, "a.test", "b.test")).Rules()); s != "[a.test b.test]" {
		t.Errorf("rules = %s", s)
	}
}
