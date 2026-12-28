package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerAccessValidation(t *testing.T) {
	dataDir := t.TempDir()
	cases := []struct {
		name string
		in   ServerConfig
		want string // error text, "" for valid
	}{
		{"plain local", ServerConfig{Addr: "127.0.0.1:8789"}, ""},
		{"public url behind a proxy", ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://p.example.ts.net/"}, ""},
		{"public url with a path", ServerConfig{PublicURL: "https://p.example.com/platform"}, "without a path"},
		{"unknown tls", ServerConfig{TLS: "yes", PublicURL: "https://p.example.com"}, `must be "", "acme" or "files"`},
		{"tls without url", ServerConfig{TLS: "acme"}, "needs server.public_url"},
		{"tls with http url", ServerConfig{TLS: "acme", PublicURL: "http://p.example.com"}, "needs server.public_url"},
		{"acme on an IP", ServerConfig{TLS: "acme", PublicURL: "https://203.0.113.5"}, "DNS name"},
		{"acme bare name", ServerConfig{TLS: "acme", PublicURL: "https://platform"}, "DNS name"},
		{"acme", ServerConfig{Addr: "127.0.0.1:8789", TLS: "acme", PublicURL: "https://p.example.com"}, ""},
		{"acme bad ca", ServerConfig{Addr: "127.0.0.1:8789", TLS: "acme", PublicURL: "https://p.example.com", ACMECA: "http://ca"}, "acme_ca"},
		{"acme with files", ServerConfig{Addr: "127.0.0.1:8789", TLS: "acme", PublicURL: "https://p.example.com", TLSCert: "c"}, "tls_cert"},
		{"files missing key", ServerConfig{TLS: "files", PublicURL: "https://p.example.com", TLSCert: "c"}, "tls_key"},
		{"https on addr's port", ServerConfig{Addr: "0.0.0.0:8789", TLS: "files", PublicURL: "https://p.example.com", TLSCert: "c", TLSKey: "k", HTTPSAddr: ":8789"}, "same address"},
		{"redirect on https port", ServerConfig{Addr: "127.0.0.1:8789", TLS: "acme", PublicURL: "https://p.example.com", HTTPSAddr: ":443", HTTPAddr: "0.0.0.0:443"}, "must differ"},
		{"bad https addr", ServerConfig{Addr: "127.0.0.1:8789", TLS: "acme", PublicURL: "https://p.example.com", HTTPSAddr: "443"}, "host:port"},
		{"tls off ignores listeners", ServerConfig{Addr: "127.0.0.1:8789", HTTPSAddr: ":443", HTTPAddr: ":80"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.in
			err := finalizeServerAccess(&s, dataDir)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServerAccessDefaults(t *testing.T) {
	dataDir := t.TempDir()
	s := ServerConfig{Addr: "127.0.0.1:8789", TLS: " ACME ", PublicURL: "https://P.example.com/"}
	if err := finalizeServerAccess(&s, dataDir); err != nil {
		t.Fatal(err)
	}
	if s.TLS != TLSACME || s.HTTPSAddr != DefaultHTTPSAddr || s.ACMEDir != filepath.Join(dataDir, "acme") || s.PublicURL != "https://P.example.com" {
		t.Fatalf("finalized %+v", s)
	}
	if s.PublicHost() != "p.example.com" {
		t.Errorf("public host %q", s.PublicHost())
	}
	if got := s.Listeners(); len(got) != 2 || got[1] != ":443" {
		t.Errorf("listeners %v", got)
	}
	off := ServerConfig{Addr: "127.0.0.1:8789", TLS: "off", HTTPSAddr: ":443"}
	if err := finalizeServerAccess(&off, dataDir); err != nil || off.ServesTLS() || len(off.Listeners()) != 1 {
		t.Fatalf("tls off: %v %+v", err, off)
	}
}

func TestCheckExposure(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	cases := []struct {
		name   string
		in     ServerConfig
		refuse bool
	}{
		{"loopback without token", ServerConfig{Addr: "127.0.0.1:8789"}, false},
		{"localhost without token", ServerConfig{Addr: "localhost:8789"}, false},
		{"ipv6 loopback without token", ServerConfig{Addr: "[::1]:8789"}, false},
		{"every interface without token", ServerConfig{Addr: "0.0.0.0:8789"}, true},
		{"empty host without token", ServerConfig{Addr: ":8789"}, true},
		{"LAN address without token", ServerConfig{Addr: "192.168.0.5:8789"}, true},
		{"host name without token", ServerConfig{Addr: "myhost:8789"}, true},
		{"public url on loopback without token", ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://p.example.ts.net"}, true},
		{"https listener without token", ServerConfig{Addr: "127.0.0.1:8789", TLS: TLSACME, HTTPSAddr: ":443"}, true},
		{"every interface with token", ServerConfig{Addr: "0.0.0.0:8789", Token: "t"}, false},
		{"public with hashed token", ServerConfig{Addr: "0.0.0.0:8789", PublicURL: "https://p.example.com", TLS: TLSACME, HTTPSAddr: ":443", TokenSHA256: hash}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.in.CheckExposure()
			if tc.refuse != (err != nil) {
				t.Fatalf("CheckExposure() = %v, refuse %v", err, tc.refuse)
			}
			if err != nil && (!errors.Is(err, ErrExposedWithoutAuth) || !strings.Contains(err.Error(), "delta-agent token new")) {
				t.Fatalf("refusal does not say how to fix it: %v", err)
			}
		})
	}
}
