// Package oidctest is a fake OpenID Connect provider for tests: discovery,
// keys, an authorization endpoint that signs whoever the test names in, and
// a token endpoint that checks PKCE and the client secret.
package oidctest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

var b64 = base64.RawURLEncoding

// Provider is a running fake provider. Issuer is its URL.
type Provider struct {
	Issuer       string
	ClientID     string
	ClientSecret string // "" accepts a public client

	srv *httptest.Server
	key *rsa.PrivateKey
	kid string

	mu sync.Mutex
	// Next is the person the next authorization signs in: the ID token's
	// claims besides iss, aud, exp, iat and nonce.
	Next  map[string]any
	codes map[string]pending
	// Tamper, when set, changes the claims of every ID token it issues.
	Tamper func(claims map[string]any)
	// Exchanges counts token endpoint calls.
	Exchanges int
}

type pending struct {
	claims    map[string]any
	nonce     string
	challenge string
	redirect  string
}

// New starts a provider; Close stops it.
func New(clientID, clientSecret string) *Provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	p := &Provider{ClientID: clientID, ClientSecret: clientSecret, key: key, kid: "k1", codes: map[string]pending{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	p.srv = httptest.NewServer(mux)
	p.Issuer = p.srv.URL
	return p
}

// Close stops the provider.
func (p *Provider) Close() { p.srv.Close() }

// Client is an HTTP client for the provider.
func (p *Provider) Client() *http.Client { return p.srv.Client() }

func (p *Provider) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"issuer":                                p.Issuer,
		"authorization_endpoint":                p.Issuer + "/authorize",
		"token_endpoint":                        p.Issuer + "/token",
		"jwks_uri":                              p.Issuer + "/jwks",
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "none"},
	})
}

func (p *Provider) jwks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "kid": p.kid, "use": "sig", "alg": "RS256",
		"n": b64.EncodeToString(p.key.N.Bytes()),
		"e": b64.EncodeToString(big.NewInt(int64(p.key.E)).Bytes()),
	}}})
}

// Authorize follows an authorization URL as the browser would after the
// person signed in at the provider, and returns the callback URL the
// provider redirects to (with code and state, or error).
func (p *Provider) Authorize(authURL string) (string, error) {
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}).Get(authURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return "", fmt.Errorf("oidctest: authorize answered %d", resp.StatusCode)
	}
	return resp.Header.Get("Location"), nil
}

// isValidRedirect accepts a callback on this machine, where the server under
// test runs. Nothing else is registered.
func isValidRedirect(redirect string) bool {
	u, err := url.Parse(redirect)
	return err == nil && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect := q.Get("redirect_uri")
	if !isValidRedirect(redirect) {
		http.Error(w, "redirect_uri is not registered", http.StatusBadRequest)
		return
	}
	back, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "redirect_uri", http.StatusBadRequest)
		return
	}
	out := back.Query()
	out.Set("state", q.Get("state"))
	p.mu.Lock()
	next := p.Next
	p.mu.Unlock()
	switch {
	case q.Get("client_id") != p.ClientID:
		out.Set("error", "unauthorized_client")
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		out.Set("error", "invalid_request")
	case !strings.Contains(" "+q.Get("scope")+" ", " openid "):
		out.Set("error", "invalid_scope")
	case next == nil:
		out.Set("error", "access_denied")
	default:
		code := b64.EncodeToString(randomBytes(16))
		p.mu.Lock()
		p.codes[code] = pending{claims: next, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: redirect}
		p.mu.Unlock()
		out.Set("code", code)
	}
	back.RawQuery = out.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, "invalid_request")
		return
	}
	p.mu.Lock()
	p.Exchanges++
	code := r.PostForm.Get("code")
	pend, ok := p.codes[code]
	delete(p.codes, code)
	tamper := p.Tamper
	p.mu.Unlock()
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok, r.PostForm.Get("grant_type") != "authorization_code", r.PostForm.Get("redirect_uri") != pend.redirect:
		tokenError(w, "invalid_grant")
		return
	case id != p.ClientID || secret != p.ClientSecret:
		tokenError(w, "invalid_client")
		return
	case b64.EncodeToString(sum[:]) != pend.challenge:
		tokenError(w, "invalid_grant")
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": p.Issuer, "aud": p.ClientID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "nonce": pend.nonce}
	for k, v := range pend.claims {
		claims[k] = v
	}
	if tamper != nil {
		tamper(claims)
	}
	writeJSON(w, map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": p.Sign(claims)})
}

// Sign makes an RS256 JWT of claims with the provider's key.
func (p *Provider) Sign(claims map[string]any) string {
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": p.kid, "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signed := b64.EncodeToString(header) + "." + b64.EncodeToString(payload)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return signed + "." + b64.EncodeToString(sig)
}

func tokenError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
