// Package servetls is the HTTPS Delta Agent serves itself for [server] tls: a
// Let's Encrypt (ACME) certificate for public_url's host, or certificate
// files read again when they change. It also builds the plain HTTP handler
// for http_addr, which answers ACME HTTP-01 challenges and redirects the rest
// to public_url.
package servetls

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"deltaagent.app/delta-agent/internal/config"
)

// Setup is what serve needs for HTTPS.
type Setup struct {
	// TLS serves the certificate on the HTTPS listener.
	TLS *tls.Config
	// Plain handles the http_addr listener: ACME HTTP-01 challenges, and a
	// redirect to public_url for everything else.
	Plain http.Handler
	// Describe names the certificate's source for the log.
	Describe string

	files *fileCert
}

// New prepares HTTPS for s, which config has validated. It reads certificate
// files at once so a wrong path fails the start, not the first visitor.
func New(s config.ServerConfig, logger *slog.Logger) (*Setup, error) {
	redirect := Redirect(s.PublicURL)
	switch s.TLS {
	case config.TLSACME:
		host := s.PublicHost()
		m := &autocert.Manager{
			// Using Let's Encrypt means accepting its subscriber agreement;
			// setting tls = "acme" is that choice.
			Prompt:     autocert.AcceptTOS,
			Cache:      autocert.DirCache(s.ACMEDir),
			HostPolicy: autocert.HostWhitelist(host),
			Email:      s.ACMEEmail,
		}
		if s.ACMECA != "" {
			m.Client = &acme.Client{DirectoryURL: s.ACMECA}
		}
		cfg := m.TLSConfig()
		cfg.MinVersion = tls.VersionTLS12
		cfg.GetCertificate = acmeFailures(m.GetCertificate, host, logger)
		ca := s.ACMECA
		if ca == "" {
			ca = autocert.DefaultACMEDirectory
		}
		return &Setup{TLS: cfg, Plain: m.HTTPHandler(redirect), Describe: "acme " + host + " from " + ca}, nil
	case config.TLSFiles:
		fc := &fileCert{certPath: s.TLSCert, keyPath: s.TLSKey, log: logger}
		if err := fc.load(); err != nil {
			return nil, err
		}
		cfg := &tls.Config{
			MinVersion:     tls.VersionTLS12,
			NextProtos:     []string{"h2", "http/1.1"},
			GetCertificate: fc.get,
		}
		return &Setup{TLS: cfg, Plain: redirect, Describe: "files " + s.TLSCert, files: fc}, nil
	}
	return nil, errors.New("servetls: [server] tls is off")
}

// acmeFailureEvery is how often a failing certificate order is logged while
// browsers keep trying.
const acmeFailureEvery = time.Minute

// acmeFailures logs why autocert could not get public_url's certificate,
// which it otherwise reports only to the handshake that asked: a wrong DNS
// record, closed ports, a rate limit. Hellos for other names (scanners, an
// address without a name) are refused quietly, as before.
func acmeFailures(get func(*tls.ClientHelloInfo) (*tls.Certificate, error), host string, logger *slog.Logger) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var mu sync.Mutex
	var last time.Time
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		cert, err := get(hello)
		if err != nil && strings.EqualFold(strings.TrimSuffix(hello.ServerName, "."), host) {
			mu.Lock()
			due := time.Since(last) >= acmeFailureEvery
			if due {
				last = time.Now()
			}
			mu.Unlock()
			if due {
				logger.Warn("acme: no certificate for public_url's host yet", "host", host, "err", err)
			}
		}
		return cert, err
	}
}

// ErrorLog is the error log for Delta Agent's HTTP servers. A TLS handshake
// error is mostly noise (scanners, a dropped connection) and goes to debug;
// whatever else net/http reports, such as a handler's panic, is a warning.
func ErrorLog(logger *slog.Logger) *log.Logger {
	return log.New(errorLogWriter{logger}, "", 0)
}

type errorLogWriter struct{ logger *slog.Logger }

func (w errorLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\n")
	level := slog.LevelWarn
	if strings.Contains(msg, "TLS handshake error") {
		level = slog.LevelDebug
	}
	w.logger.Log(context.Background(), level, "http server", "err", msg)
	return len(p), nil
}

// Redirect sends every request to the same path under publicURL.
func Redirect(publicURL string) http.Handler {
	base := strings.TrimRight(publicURL, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 308 keeps the method, so a POST sent to http:// is not turned
		// into a GET.
		http.Redirect(w, r, base+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

// HSTS tells a browser that reached Delta Agent over its own HTTPS to use HTTPS
// for this host from now on.
func HSTS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// fileCertRecheck is how often a handshake looks at the files again.
const fileCertRecheck = 30 * time.Second

// fileCert serves a certificate from PEM files and loads them again when
// either changes, so an ACME client or certificate tool can renew it in place.
type fileCert struct {
	certPath, keyPath string
	log               *slog.Logger

	mu      sync.Mutex
	cert    *tls.Certificate
	stamp   string
	checked time.Time
}

func fileStamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			b.WriteString("missing;")
			continue
		}
		fmt.Fprintf(&b, "%d:%d;", info.Size(), info.ModTime().UnixNano())
	}
	return b.String()
}

func (f *fileCert) load() error {
	stamp := fileStamp(f.certPath, f.keyPath)
	cert, err := tls.LoadX509KeyPair(f.certPath, f.keyPath)
	if err != nil {
		return fmt.Errorf("servetls: read [server] tls_cert and tls_key: %w", err)
	}
	f.mu.Lock()
	f.cert, f.stamp, f.checked = &cert, stamp, time.Now()
	f.mu.Unlock()
	return nil
}

func (f *fileCert) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	if time.Since(f.checked) < fileCertRecheck {
		cert := f.cert
		f.mu.Unlock()
		return cert, nil
	}
	f.checked = time.Now()
	changed := fileStamp(f.certPath, f.keyPath) != f.stamp
	cert := f.cert
	f.mu.Unlock()
	if !changed {
		return cert, nil
	}
	// A renewal writes two files; one half-written pair fails to load and
	// the old certificate serves until the next check.
	if err := f.load(); err != nil {
		f.log.Warn("certificate files changed but do not load; serving the previous certificate", "err", err)
		f.mu.Lock()
		f.checked = time.Now()
		f.mu.Unlock()
		return cert, nil
	}
	f.log.Info("certificate files reloaded", "cert", f.certPath)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cert, nil
}
