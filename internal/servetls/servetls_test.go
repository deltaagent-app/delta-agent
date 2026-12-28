package servetls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
)

// writeCert writes a self-signed certificate for host, valid until notAfter.
func writeCert(t *testing.T, dir, host string, notAfter time.Time) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestRedirectKeepsPathAndMethod(t *testing.T) {
	rec := httptest.NewRecorder()
	Redirect("https://p.example.com").ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://p.example.com/api/tasks?x=1", nil))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://p.example.com/api/tasks?x=1" {
		t.Fatalf("redirect %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHSTSOnlyOverTLS(t *testing.T) {
	h := HSTS(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if plain.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS on plain HTTP")
	}
	secure := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://p.example.com/", nil)
	req.TLS = &tls.ConnectionState{}
	h.ServeHTTP(secure, req)
	if !strings.HasPrefix(secure.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Fatal("no HSTS over TLS")
	}
}

func TestFilesServeAndReload(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeCert(t, dir, "p.example.com", time.Now().Add(48*time.Hour))
	s := config.ServerConfig{TLS: config.TLSFiles, PublicURL: "https://p.example.com", TLSCert: certPath, TLSKey: keyPath}
	setup, err := New(s, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	srv.TLS = setup.TLS
	srv.StartTLS()
	defer srv.Close()

	leaf := func() *x509.Certificate {
		t.Helper()
		conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{ServerName: "p.example.com", InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0]
	}
	first := leaf()
	if first.DNSNames[0] != "p.example.com" {
		t.Fatalf("served %v", first.DNSNames)
	}

	// A renewed pair is served after the next check; a broken one is not.
	writeCert(t, dir, "p.example.com", time.Now().Add(96*time.Hour))
	fc := fileCertOf(t, setup)
	fc.mu.Lock()
	fc.checked = time.Time{}
	fc.mu.Unlock()
	if renewed := leaf(); renewed.SerialNumber.Cmp(first.SerialNumber) == 0 {
		t.Fatal("renewed certificate not served")
	}
	current := leaf()
	if err := os.WriteFile(certPath, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	fc.checked = time.Time{}
	fc.mu.Unlock()
	if kept := leaf(); kept.SerialNumber.Cmp(current.SerialNumber) != 0 {
		t.Fatal("a broken renewal replaced the certificate")
	}
}

// fileCertOf reaches the fileCert behind a files setup's GetCertificate.
func fileCertOf(t *testing.T, s *Setup) *fileCert {
	t.Helper()
	fc := s.files
	if fc == nil {
		t.Fatal("no file certificate")
	}
	return fc
}

func TestFilesFailFast(t *testing.T) {
	s := config.ServerConfig{TLS: config.TLSFiles, PublicURL: "https://p.example.com", TLSCert: "/nonexistent/cert.pem", TLSKey: "/nonexistent/key.pem"}
	if _, err := New(s, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "tls_cert") {
		t.Fatalf("err = %v", err)
	}
}

func TestACMESetup(t *testing.T) {
	s := config.ServerConfig{TLS: config.TLSACME, PublicURL: "https://p.example.com", ACMEDir: t.TempDir(), ACMECA: "https://acme-staging-v02.api.letsencrypt.org/directory"}
	setup, err := New(s, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(setup.Describe, "staging") || setup.Plain == nil {
		t.Fatalf("setup %+v", setup)
	}
	hasALPN := false
	for _, p := range setup.TLS.NextProtos {
		hasALPN = hasALPN || p == "acme-tls/1"
	}
	if !hasALPN {
		t.Fatalf("TLS-ALPN-01 not offered: %v", setup.TLS.NextProtos)
	}
	// Another host is refused before any request to the CA.
	if _, err := setup.TLS.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example.com"}); err == nil {
		t.Fatal("a certificate was attempted for another host")
	}
	// The plain listener redirects what is not a challenge.
	rec := httptest.NewRecorder()
	setup.Plain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://p.example.com/tasks", nil))
	if rec.Code/100 != 3 || !strings.HasPrefix(rec.Header().Get("Location"), "https://p.example.com/tasks") {
		t.Fatalf("plain listener %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// A handler's panic stays visible at the default level; a scanner's failed
// handshake does not.
func TestErrorLogLevels(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	l := ErrorLog(logger)
	l.Printf("http: TLS handshake error from 1.2.3.4:5: EOF")
	l.Printf("http: panic serving 1.2.3.4:5: boom\ngoroutine 1 [running]:")
	out := buf.String()
	if strings.Contains(out, "TLS handshake") {
		t.Fatalf("handshake noise logged at info: %s", out)
	}
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "panic serving") {
		t.Fatalf("panic not logged as a warning: %s", out)
	}
}

// A failed order for public_url's host is logged, at most once a minute;
// a hello for another name is not.
func TestACMEFailuresLogged(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	get := acmeFailures(func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return nil, errors.New("acme: authorization error: connection refused")
	}, "p.example.com", logger)
	for _, name := range []string{"other.example.com", "", "P.example.com", "p.example.com"} {
		if _, err := get(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Fatal("error swallowed")
		}
	}
	out := buf.String()
	if n := strings.Count(out, "level=WARN"); n != 1 || !strings.Contains(out, "connection refused") || !strings.Contains(out, "host=p.example.com") {
		t.Fatalf("want one warning for the public host, got:\n%s", out)
	}
}
