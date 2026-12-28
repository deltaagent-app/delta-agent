package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"deltaagent.app/delta-agent/internal/oidc"
	"deltaagent.app/delta-agent/internal/oidc/oidctest"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

// forwardedTransport makes requests look like they came through the local
// reverse proxy with X-Forwarded-For set to one test client.
type forwardedTransport struct {
	ip   string
	base http.RoundTripper
}

func (f forwardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("X-Forwarded-For", f.ip)
	base := f.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func newForwardedPerson(t *testing.T, base, ip string) *person {
	t.Helper()
	p := newPerson(t, base)
	p.client.Transport = forwardedTransport{ip: ip}
	return p
}

func TestPasskeyOptionsAreLimitedPerClient(t *testing.T) {
	local, _, _, ada := signInServer(t)
	a := webauthntest.New(local)
	registerAPIPasskey(t, ada, a)

	flood := newForwardedPerson(t, local, "203.0.113.10")
	for range signInStartsPerWindow {
		var ch orchestrator.PasskeyChallenge
		if code, raw := flood.do(http.MethodPost, "/api/auth/passkey/options", map[string]any{}, &ch); code != http.StatusOK || ch.Flow == "" {
			t.Fatalf("passkey options = %d %s", code, raw)
		}
	}
	flood.wantRefused(http.MethodPost, "/api/auth/passkey/options", map[string]any{}, http.StatusTooManyRequests, "too_many_attempts")
	code, hdr, raw := doRequest(t, flood.client, http.MethodPost, local+"/api/auth/passkey/options", map[string]any{}, nil)
	if code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("limited passkey options = %d Retry-After=%q %s", code, hdr.Get("Retry-After"), raw)
	}

	// Another client can start and finish a passkey sign-in while the first is held.
	other := newForwardedPerson(t, local, "203.0.113.11")
	var ch orchestrator.PasskeyChallenge
	if code, raw := other.do(http.MethodPost, "/api/auth/passkey/options", map[string]any{}, &ch); code != http.StatusOK || ch.Flow == "" {
		t.Fatalf("other passkey options = %d %s", code, raw)
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	if code, raw := other.do(http.MethodPost, "/api/auth/passkey", map[string]any{"flow": ch.Flow, "credential": resp}, nil); code != http.StatusOK {
		t.Fatalf("other passkey sign-in = %d %s", code, raw)
	}
	if st := other.status(); !st.Authenticated || st.User == nil || st.User.Username != "ada" {
		t.Fatalf("other client after passkey sign-in = %+v", st)
	}
}

func TestOIDCStartsAreLimitedPerClient(t *testing.T) {
	_, ip, orch, ada := signInServer(t)
	p := oidctest.New("platform", "client-secret")
	t.Cleanup(p.Close)
	orch.SetOIDCClient(oidc.NewClient(p.Client()))
	var view orchestrator.SignInSettings
	if code, raw := ada.do(http.MethodPatch, "/api/admin/sign-in", map[string]any{
		"oidc": map[string]any{"issuer": p.Issuer, "client_id": "platform", "label": "Example ID"},
	}, &view); code != http.StatusOK {
		t.Fatalf("configure single sign-on = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodPut, "/api/admin/sign-in/oidc-secret", map[string]any{"secret": "client-secret"}, &view); code != http.StatusOK {
		t.Fatalf("set client secret = %d %s", code, raw)
	}

	flood := newForwardedPerson(t, ip, "203.0.113.20")
	for range signInStartsPerWindow {
		var out struct {
			URL string `json:"url"`
		}
		if code, raw := flood.do(http.MethodPost, "/api/auth/oidc/start", map[string]any{}, &out); code != http.StatusOK || out.URL == "" {
			t.Fatalf("single sign-on start = %d %s", code, raw)
		}
	}
	flood.wantRefused(http.MethodPost, "/api/auth/oidc/start", map[string]any{}, http.StatusTooManyRequests, "too_many_attempts")
	code, hdr, raw := doRequest(t, flood.client, http.MethodPost, ip+"/api/auth/oidc/start", map[string]any{}, nil)
	if code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("limited single sign-on start = %d Retry-After=%q %s", code, hdr.Get("Retry-After"), raw)
	}

	// Another client can start and finish single sign-on while the first is held.
	p.Next = map[string]any{"sub": "ada-1", "email": "ada@example.test", "email_verified": true}
	other := newForwardedPerson(t, ip, "203.0.113.21")
	other.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var out struct {
		URL string `json:"url"`
	}
	if code, raw := other.do(http.MethodPost, "/api/auth/oidc/start", map[string]any{}, &out); code != http.StatusOK || out.URL == "" {
		t.Fatalf("other single sign-on start = %d %s", code, raw)
	}
	back, err := p.Authorize(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := other.client.Get(back)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("other single sign-on callback = %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || loc.Path != "/" || loc.Query().Get("sign_in_error") != "" {
		t.Fatalf("other single sign-on went to %v (%v)", loc, err)
	}
	if st := other.status(); !st.Authenticated || st.User == nil || st.User.Username != "ada" {
		t.Fatalf("other client after single sign-on = %+v", st)
	}
}

func TestClientAddress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remote    string
		forwarded string
		realIP    string
		want      string
	}{
		{"remote address", "203.0.113.9:4321", "", "", "203.0.113.9"},
		{"remote ignores forwarded", "203.0.113.9:4321", "198.51.100.2", "198.51.100.3", "203.0.113.9"},
		{"forwarded from local proxy", "127.0.0.1:4321", "203.0.113.7", "", "203.0.113.7"},
		{"rightmost forwarded entry", "127.0.0.1:4321", "198.51.100.2, 203.0.113.7", "", "203.0.113.7"},
		{"skip local proxy hop", "127.0.0.1:4321", "203.0.113.7, 127.0.0.1", "", "203.0.113.7"},
		{"real IP fallback", "127.0.0.1:4321", "", "203.0.113.8", "203.0.113.8"},
		{"loopback peer without headers", "127.0.0.1:4321", "", "", "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://localhost/api/auth/passkey/options", nil)
			r.RemoteAddr = tc.remote
			if tc.forwarded != "" {
				r.Header.Set("X-Forwarded-For", tc.forwarded)
			}
			if tc.realIP != "" {
				r.Header.Set("X-Real-IP", tc.realIP)
			}
			if got := clientAddress(r); got != tc.want {
				t.Errorf("clientAddress = %q, want %q", got, tc.want)
			}
		})
	}
}
