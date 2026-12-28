package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// newPhase4Server builds an API server with no herdr client. Tests that need
// runs use the fake-herdr helpers instead.
func newPhase4Server(t *testing.T, opts Options, mutate func(*config.Config)) (*httptest.Server, *orchestrator.Orchestrator, *store.Store) {
	t.Helper()
	installAPIFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Storage.BackupDir = filepath.Join(t.TempDir(), "backups")
	if mutate != nil {
		mutate(&cfg)
	}
	orch := orchestrator.New(orchestrator.Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	if opts.UI == nil {
		opts.UI = testUI
	}
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", opts).Handler())
	t.Cleanup(srv.Close)
	return srv, orch, st
}

// doRequest is doJSON with explicit headers and an optional cookie jar.
func doRequest(t *testing.T, client *http.Client, method, target string, body any, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, target, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func decodeErr(t *testing.T, raw []byte) errBody {
	t.Helper()
	var body errBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode error body %q: %v", raw, err)
	}
	return body
}

func TestAuthDisabledKeepsPhase3Behavior(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, nil)

	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil, nil); code != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200", code)
	}
	code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/auth/status", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("auth status = %d", code)
	}
	var status struct {
		Required      bool `json:"required"`
		Authenticated bool `json:"authenticated"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		t.Fatal(err)
	}
	if status.Required || !status.Authenticated {
		t.Fatalf("auth status = %+v, want required=false authenticated=true", status)
	}

	// Logging in while auth is disabled is a harmless no-op and sets no cookie.
	code, hdr, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
		map[string]any{"token": "anything"}, nil)
	if code != http.StatusOK {
		t.Fatalf("session status = %d (%s)", code, raw)
	}
	if len(hdr.Values("Set-Cookie")) != 0 {
		t.Fatalf("auth disabled set a cookie: %v", hdr.Values("Set-Cookie"))
	}
}

func TestAuthTokenMatrix(t *testing.T) {
	const token = "s3cret-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, nil)

	// Public endpoints stay public.
	for _, path := range []string{"/api/health", "/api/metrics"} {
		if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+path, nil, nil); code != http.StatusOK {
			t.Errorf("%s = %d, want public 200", path, code)
		}
	}
	// The SPA must load so it can show the token screen.
	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/", nil, nil); code != http.StatusOK {
		t.Errorf("SPA = %d, want public 200", code)
	}

	// Protected without credentials.
	code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated dashboard = %d, want 401", code)
	}
	if got := decodeErr(t, raw).Error.Code; got != "unauthorized" {
		t.Fatalf("error code = %q, want unauthorized", got)
	}
	if code, _, _ := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/admin/backup", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin backup = %d, want 401", code)
	}
	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/export", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin export = %d, want 401", code)
	}

	// Auth status reports the requirement without credentials.
	var status struct {
		Required      bool `json:"required"`
		Authenticated bool `json:"authenticated"`
	}
	if code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/auth/status", nil, nil); code != http.StatusOK ||
		json.Unmarshal(raw, &status) != nil {
		t.Fatalf("auth status = %d (%s)", code, raw)
	}
	if !status.Required || status.Authenticated {
		t.Fatalf("auth status = %+v, want required & unauthenticated", status)
	}

	// A wrong token is rejected and never echoed.
	code, hdr, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
		map[string]any{"token": "wrong"}, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d, want 401", code)
	}
	if got := decodeErr(t, raw).Error.Code; got != "unauthorized" {
		t.Fatalf("wrong token code = %q", got)
	}
	if len(hdr.Values("Set-Cookie")) != 0 {
		t.Fatal("wrong token set a cookie")
	}
	if bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte("wrong")) {
		t.Fatalf("auth response echoed a token: %s", raw)
	}

	// The right token sets the cookie and does not echo the secret.
	code, hdr, raw = doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
		map[string]any{"token": token}, nil)
	if code != http.StatusOK {
		t.Fatalf("login = %d (%s)", code, raw)
	}
	if bytes.Contains(raw, []byte(token)) {
		t.Fatalf("login response echoed the token: %s", raw)
	}
	cookies := hdr.Values("Set-Cookie")
	if len(cookies) != 1 || !strings.Contains(cookies[0], authCookieName+"=") {
		t.Fatalf("cookies = %v", cookies)
	}
	lower := strings.ToLower(cookies[0])
	for _, want := range []string{"httponly", "samesite=strict", "path=/", "max-age=2592000"} {
		if !strings.Contains(lower, want) {
			t.Errorf("cookie missing %q: %s", want, cookies[0])
		}
	}

	// Cookie, bearer and X-Platform-Token all authenticate.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	cookieClient := &http.Client{Jar: jar}
	u, _ := url.Parse(srv.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: authCookieName, Value: token, Path: "/"}})
	if code, _, _ := doRequest(t, cookieClient, "GET", srv.URL+"/api/dashboard", nil, nil); code != http.StatusOK {
		t.Errorf("cookie dashboard = %d, want 200", code)
	}
	for name, headers := range map[string]map[string]string{
		"bearer":       {"Authorization": "Bearer " + token},
		"x-token":      {"X-Platform-Token": token},
		"bearer lower": {"Authorization": "bearer " + token},
	} {
		if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil, headers); code != http.StatusOK {
			t.Errorf("%s dashboard = %d, want 200", name, code)
		}
	}
	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil,
		map[string]string{"Authorization": "Bearer nope"}); code != http.StatusUnauthorized {
		t.Errorf("bad bearer = %d, want 401", code)
	}
	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil,
		map[string]string{"X-Platform-Token": "nope"}); code != http.StatusUnauthorized {
		t.Errorf("bad x-token = %d, want 401", code)
	}

	// Admin endpoints are protected by the same guard and accept a bearer.
	if code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/admin/backup", nil,
		map[string]string{"Authorization": "Bearer " + token}); code != http.StatusOK {
		t.Errorf("authenticated backup = %d (%s)", code, raw)
	}
}

func TestAuthenticatedSSEWithCookie(t *testing.T) {
	const token = "sse-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, nil)

	// EventSource cannot set Authorization; an unauthenticated stream is 401.
	resp, err := http.Get(srv.URL + "/api/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated SSE = %d, want 401", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testWaitBound(t))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: token, Path: "/"})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated SSE = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("SSE content-type = %q", ct)
	}
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE frame: %v", err)
	}
	if !strings.HasPrefix(line, "id: ") {
		t.Fatalf("first SSE line = %q, want an id", line)
	}
}

func TestOriginGuard(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, nil)

	post := func(headers map[string]string) (int, http.Header, []byte) {
		return doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
			map[string]any{"token": "x"}, headers)
	}

	code, hdr, raw := post(map[string]string{"Origin": "http://evil.example"})
	if code != http.StatusForbidden {
		t.Fatalf("evil origin = %d, want 403 (%s)", code, raw)
	}
	if got := decodeErr(t, raw).Error.Code; got != "origin_forbidden" {
		t.Fatalf("origin error code = %q", got)
	}
	if vary := hdr.Values("Vary"); len(vary) == 0 || !strings.Contains(strings.Join(vary, ","), "Origin") {
		t.Fatalf("Vary = %v, want Origin", vary)
	}

	// Same-origin, absent Origin and GET are all fine.
	if code, _, raw := post(map[string]string{"Origin": srv.URL}); code != http.StatusOK {
		t.Fatalf("same origin = %d (%s)", code, raw)
	}
	if code, _, raw := post(nil); code != http.StatusOK {
		t.Fatalf("no origin = %d (%s)", code, raw)
	}
	if code, _, _ := post(map[string]string{"Origin": "null"}); code != http.StatusForbidden {
		t.Fatalf("null origin = %d, want 403", code)
	}
	if code, _, _ := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/dashboard", nil,
		map[string]string{"Origin": "http://evil.example"}); code != http.StatusOK {
		t.Fatalf("GET with origin = %d, want 200", code)
	}

	// Explicit allow-list, by full origin and by bare host.
	allowed, _, _ := newPhase4Server(t, Options{
		AllowedOrigins: []string{"https://ui.example", "localhost"},
	}, nil)
	if code, _, raw := doRequest(t, http.DefaultClient, "POST", allowed.URL+"/api/auth/session",
		map[string]any{"token": "x"}, map[string]string{"Origin": "https://ui.example"}); code != http.StatusOK {
		t.Fatalf("allowed origin = %d (%s)", code, raw)
	}
	if code, _, raw := doRequest(t, http.DefaultClient, "POST", allowed.URL+"/api/auth/session",
		map[string]any{"token": "x"}, map[string]string{"Origin": "http://localhost:5173"}); code != http.StatusOK {
		t.Fatalf("allowed bare host = %d (%s)", code, raw)
	}
}

func TestOriginDefaultPortNormalization(t *testing.T) {
	_, orch, _ := newPhase4Server(t, Options{}, nil)
	handler := NewWithOptions(orch, nil, "test", Options{AllowedHosts: []string{"example.com"}}).Handler()

	cases := []struct {
		name   string
		host   string
		origin string
		proto  string
		want   int
	}{
		{name: "http default port", host: "example.com:80", origin: "http://example.com", want: http.StatusOK},
		{name: "https default port via proxy", host: "example.com", origin: "https://example.com", proto: "https", want: http.StatusOK},
		{name: "https origin on http request", host: "example.com", origin: "https://example.com", want: http.StatusForbidden},
		{name: "port mismatch", host: "example.com:8789", origin: "http://example.com:9000", want: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "http://example.com/api/auth/session",
				strings.NewReader(`{"token":"x"}`))
			req.Host = tc.host
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", tc.origin)
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestGuardRejectsNonCanonicalAPIPaths(t *testing.T) {
	const token = "canonical-probe-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, nil)

	probes := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
	}{
		{
			name:   "encoded traversal to public health",
			method: "GET",
			path:   "/api/tasks/..%2f..%2fhealth/conversation",
		},
		{
			name:   "encoded traversal to unknown template",
			method: "GET",
			path:   "/api/templates/..%2f..%2fx",
		},
		{
			name:   "encoded backslash separator",
			method: "GET",
			path:   "/api/tasks/..%5c..%5chealth/conversation",
		},
		{
			name:    "encoded traversal with evil origin",
			method:  "POST",
			path:    "/api/tasks/..%2f..%2fx/stop",
			headers: map[string]string{"Origin": "http://evil.example"},
		},
		{
			name:   "encoded traversal inside events stream",
			method: "GET",
			path:   "/api/events/..%2f..%2fhealth",
		},
	}
	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			code, _, raw := doRequest(t, http.DefaultClient, probe.method, srv.URL+probe.path, nil, probe.headers)
			if code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", code, raw)
			}
			if got := decodeErr(t, raw).Error.Code; got != "invalid_path" {
				t.Fatalf("error code = %q, want invalid_path", got)
			}
			// A handler would have answered not_found for /x or returned JSON
			// with a task/messages key. The guard must never dispatch it.
			if bytes.Contains(raw, []byte("not_found")) || bytes.Contains(raw, []byte(`"messages"`)) {
				t.Fatalf("request reached a handler: %s", raw)
			}
		})
	}

	// A normal request is still protected by the token gate; the SSE stream
	// goes through the same guard.
	for _, path := range []string{"/api/tasks", "/api/events/stream"} {
		code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+path, nil, nil)
		if code != http.StatusUnauthorized {
			t.Fatalf("%s without token = %d, want 401 (%s)", path, code, raw)
		}
	}

	// And a valid credential still works on a normal route.
	if code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/tasks", nil,
		map[string]string{"Authorization": "Bearer " + token}); code != http.StatusOK {
		t.Fatalf("authenticated /api/tasks = %d (%s)", code, raw)
	}
}

// doWithHost performs a request against srv but overrides the Host header, so
// the DNS-rebinding guard can be exercised against a real listener.
func doWithHost(t *testing.T, method, target, host string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func TestHostGuard(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{
		AllowedHosts: []string{"Machine.Tailnet:8789"},
	}, nil)

	// An unknown Host is rejected for every API path, including health.
	for _, path := range []string{"/api/tasks", "/api/health", "/api/metrics", "/api/events/stream"} {
		code, raw := doWithHost(t, "GET", srv.URL+path, "evil.example")
		if code != http.StatusForbidden {
			t.Fatalf("%s with evil host = %d, want 403 (%s)", path, code, raw)
		}
		if got := decodeErr(t, raw).Error.Code; got != "host_forbidden" {
			t.Fatalf("%s error code = %q, want host_forbidden", path, got)
		}
	}

	// Loopback is always accepted.
	if code, raw := doWithHost(t, "GET", srv.URL+"/api/tasks", "127.0.0.1:8789"); code != http.StatusOK {
		t.Fatalf("loopback host = %d (%s)", code, raw)
	}
	// The configured tailnet name is accepted case-insensitively and the port
	// on the request is irrelevant.
	if code, raw := doWithHost(t, "GET", srv.URL+"/api/tasks", "machine.tailnet:8789"); code != http.StatusOK {
		t.Fatalf("allowed tailnet host = %d (%s)", code, raw)
	}
	if code, raw := doWithHost(t, "GET", srv.URL+"/api/tasks", "MACHINE.TAILNET"); code != http.StatusOK {
		t.Fatalf("uppercase allowed host = %d (%s)", code, raw)
	}

	// The SPA shell stays reachable with an unknown Host so a remote user can
	// see the UI (its API calls fail with host_forbidden).
	code, raw := doWithHost(t, "GET", srv.URL+"/", "evil.example")
	if code != http.StatusOK || !bytes.Contains(bytes.ToLower(raw), []byte("<html")) {
		t.Fatalf("SPA with evil host = %d (%s)", code, raw[:min(len(raw), 80)])
	}

	// A concrete bind address is implicitly allowed; a wildcard bind is not.
	addrSrv, _, _ := newPhase4Server(t, Options{Addr: "machine.tailnet:8789"}, nil)
	if code, raw := doWithHost(t, "GET", addrSrv.URL+"/api/tasks", "machine.tailnet"); code != http.StatusOK {
		t.Fatalf("listen-addr host = %d (%s)", code, raw)
	}
	wildcard, _, _ := newPhase4Server(t, Options{Addr: "0.0.0.0:8789"}, nil)
	if code, _ := doWithHost(t, "GET", wildcard.URL+"/api/tasks", "anything.example"); code != http.StatusForbidden {
		t.Fatalf("wildcard bind accepted an arbitrary host: %d", code)
	}
}

// public_url is the remote access switch: its host and origin pass the
// guards without allowed_hosts or allowed_origins.
func TestPublicURLHostAndOrigin(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{Addr: "127.0.0.1:8789", PublicURL: "https://Platform.Example.com"}, nil)
	if code, raw := doWithHost(t, "GET", srv.URL+"/api/tasks", "platform.example.com"); code != http.StatusOK {
		t.Fatalf("public host = %d (%s)", code, raw)
	}
	if code, _ := doWithHost(t, "GET", srv.URL+"/api/tasks", "other.example.com"); code != http.StatusForbidden {
		t.Fatalf("another host = %d, want 403", code)
	}
	// A proxy that rewrites Host to loopback still sends the browser's
	// Origin: public_url's origin is accepted, another is not.
	post := func(origin string) int {
		code, _, _ := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
			map[string]any{"token": ""}, map[string]string{"Origin": origin})
		return code
	}
	if code := post("https://platform.example.com"); code != http.StatusOK {
		t.Fatalf("public origin = %d", code)
	}
	if code := post("https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("another origin = %d, want 403", code)
	}
}

// A proxy that serves an https public_url need not say so: the cookie for
// that host is Secure anyway.
func TestAuthCookieSecureForHTTPSPublicURL(t *testing.T) {
	const token = "public-cookie-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token, PublicURL: "https://p.example.ts.net"}, nil)
	cookie := func(host string) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"token": token})
		req, err := http.NewRequest("POST", srv.URL+"/api/auth/session", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("session via %s = %d", host, resp.StatusCode)
		}
		return resp.Header.Get("Set-Cookie")
	}
	if c := cookie("p.example.ts.net"); !strings.Contains(c, "Secure") {
		t.Fatalf("cookie via the public host = %q, want Secure", c)
	}
	if c := cookie("p.example.ts.net:443"); !strings.Contains(c, "Secure") {
		t.Fatalf("cookie via the public host and port = %q, want Secure", c)
	}
	// The plain listener reached by name: http://p.example.ts.net:8789.
	if c := cookie("p.example.ts.net:8789"); strings.Contains(c, "Secure") {
		t.Fatalf("cookie via the plain port = %q, want not Secure", c)
	}
	if c := cookie("127.0.0.1:8789"); strings.Contains(c, "Secure") {
		t.Fatalf("cookie via loopback = %q, want not Secure", c)
	}
}

func TestAuthCookieSecureBehindTLSProxy(t *testing.T) {
	const token = "secure-cookie-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, nil)

	code, hdr, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
		map[string]any{"token": token}, map[string]string{"X-Forwarded-Proto": "https"})
	if code != http.StatusOK {
		t.Fatalf("session = %d (%s)", code, raw)
	}
	cookies := hdr.Values("Set-Cookie")
	if len(cookies) != 1 || !strings.Contains(cookies[0], "Secure") {
		t.Fatalf("proxied https cookie = %v, want Secure", cookies)
	}

	code, hdr, raw = doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/auth/session",
		map[string]any{"token": token}, nil)
	if code != http.StatusOK {
		t.Fatalf("plain session = %d (%s)", code, raw)
	}
	cookies = hdr.Values("Set-Cookie")
	if len(cookies) != 1 || strings.Contains(strings.ToLower(cookies[0]), "; secure") {
		t.Fatalf("plain http cookie = %v, want no Secure", cookies)
	}
}

func TestMetricsShape(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{Token: "ignored"}, nil)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, task := range []model.Task{
		{ID: "tsk_metric_queued", Title: "queued", Prompt: "p", RepoPath: "/r", AgentKind: "claude", Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now},
		{ID: "tsk_metric_running", Title: "running", Prompt: "p", RepoPath: "/r", AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_metric", TaskID: "tsk_metric_running", Attempt: 1,
		HerdrSession: "test", AgentKind: "claude", Status: model.RunRunning,
		StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Generate at least one counted request before scraping.
	doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/health", nil, nil)
	code, hdr, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/metrics", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("metrics = %d (%s)", code, raw)
	}
	if ct := hdr.Get("Content-Type"); ct != "text/plain; version=0.0.4" {
		t.Fatalf("content-type = %q", ct)
	}
	body := string(raw)
	for _, want := range []string{
		"platform_up 1",
		"platform_uptime_seconds ",
		`platform_tasks{status="queued"} 1`,
		`platform_tasks{status="running"} 1`,
		`platform_tasks{status="needs_input"} 0`,
		"platform_active_runs 1",
		"platform_sse_subscribers 0",
		"platform_dropped_events_total 0",
		"platform_herdr_up 0",
		"platform_paused 0",
		"platform_paused_projects 0",
		`platform_http_requests_total{method="GET",status="200"} `,
		"# TYPE platform_tasks gauge",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "s3cret") {
		t.Fatal("metrics leaked a secret")
	}
}

func TestHTTPCounterBuckets(t *testing.T) {
	var counters httpCounters
	counters.observe("GET", 200)
	counters.observe("GET", 200)
	counters.observe("OPTIONS", 204)
	counters.observe("DELETE", 401)

	got := counters.snapshot()
	want := map[httpCounterKey]int64{
		{method: "GET", status: "200"}:    2,
		{method: "OTHER", status: "204"}:  1,
		{method: "DELETE", status: "401"}: 1,
	}
	if len(got) != len(want) {
		t.Fatalf("snapshot = %+v", got)
	}
	for _, c := range got {
		if want[httpCounterKey{method: c.method, status: c.status}] != c.count {
			t.Errorf("count %+v = %d", c, c.count)
		}
	}
}

func TestAdminBackupAndExport(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Storage.BackupDir = filepath.Join(t.TempDir(), "admin-backups")
	})
	ctx := t.Context()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_admin", Title: "Admin export", Prompt: "body",
		RepoPath: "/repo/admin", AgentKind: "claude", Status: model.TaskQueued,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/admin/backup", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("backup = %d (%s)", code, raw)
	}
	var backup struct {
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	}
	if err := json.Unmarshal(raw, &backup); err != nil {
		t.Fatal(err)
	}
	if backup.Bytes <= 0 || !strings.HasSuffix(backup.Path, ".db.zst") {
		t.Fatalf("backup response = %+v", backup)
	}
	if _, err := os.Stat(backup.Path); err != nil {
		t.Fatalf("backup file: %v", err)
	}
	copied, err := store.OpenReadOnlyBackup(ctx, backup.Path)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = copied.Close() }()
	if _, err := copied.GetTask(ctx, "tsk_admin"); err != nil {
		t.Fatalf("backup missing task: %v", err)
	}

	code, hdr, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/export", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("export = %d (%s)", code, raw)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="delta-agent-export-`) ||
		!strings.HasSuffix(cd, `.json"`) {
		t.Fatalf("content-disposition = %q", cd)
	}
	var doc store.Export
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if doc.Version != store.ExportVersion || len(doc.Tasks) != 1 || doc.Tasks[0].ID != "tsk_admin" {
		t.Fatalf("export = %+v", doc)
	}
}
