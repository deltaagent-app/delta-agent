// Package oidc is the OpenID Connect relying party Delta Agent signs people in
// with: discovery, the authorization code flow with PKCE, and ID token
// verification against the provider's published keys. It is stdlib only.
//
// Only what a sign-in needs is here. The ID token is the one source of
// claims (no userinfo call): a provider that should restrict sign-in by
// group must put the groups in the ID token. Tokens signed with a shared
// secret (HS256) or not at all are refused.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrProvider reports that the provider could not be reached or answered
// something unusable: discovery, keys or the token endpoint.
var ErrProvider = errors.New("oidc: provider error")

// ErrToken reports an ID token that fails a check.
var ErrToken = errors.New("oidc: ID token refused")

const (
	metadataTTL = time.Hour
	keysTTL     = time.Hour
	// keysRefetch is the least time between two key fetches for an unknown
	// key id, so a stream of forged tokens cannot make Delta Agent hammer the
	// provider.
	keysRefetch = time.Minute
	maxBody     = 1 << 20
	clockSkew   = 2 * time.Minute
	httpTimeout = 15 * time.Second
)

// Metadata is the part of the discovery document Delta Agent uses.
type Metadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
}

// Client discovers providers and verifies their tokens, caching discovery
// documents and keys. The zero value is not usable; use NewClient.
type Client struct {
	http *http.Client
	now  func() time.Time

	mu   sync.Mutex
	meta map[string]cachedMeta
	keys map[string]cachedKeys
}

type cachedMeta struct {
	m  *Metadata
	at time.Time
}

type cachedKeys struct {
	keys    []jwk
	at      time.Time
	fetched time.Time
}

// NewClient returns a client that uses h, or a client with a 15-second
// timeout when h is nil.
func NewClient(h *http.Client) *Client {
	if h == nil {
		h = &http.Client{Timeout: httpTimeout}
	}
	return &Client{http: h, now: time.Now, meta: map[string]cachedMeta{}, keys: map[string]cachedKeys{}}
}

// SetClock replaces the clock, for tests.
func (c *Client) SetClock(now func() time.Time) { c.now = now }

// CheckIssuer validates an issuer URL as configuration: https, or http to a
// loopback host (a provider on the same machine, or a test).
func CheckIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return errors.New("the issuer must be an https:// URL with no query or fragment")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if loopback(u.Hostname()) {
			return nil
		}
	}
	return errors.New("the issuer must be https:// (http:// only for a loopback host)")
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// endpointAllowed reports whether a URL the provider names may be used: the
// same scheme rules as the issuer.
func endpointAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loopback(u.Hostname()))
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }

// Discover returns the provider's metadata, from the cache when it is under
// an hour old.
func (c *Client) Discover(ctx context.Context, issuer string) (*Metadata, error) {
	c.mu.Lock()
	if m, ok := c.meta[issuer]; ok && c.now().Sub(m.at) < metadataTTL {
		c.mu.Unlock()
		return m.m, nil
	}
	c.mu.Unlock()
	m, err := c.fetchMetadata(ctx, issuer)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.meta[issuer] = cachedMeta{m: m, at: c.now()}
	c.mu.Unlock()
	return m, nil
}

func (c *Client) fetchMetadata(ctx context.Context, issuer string) (*Metadata, error) {
	if err := CheckIssuer(issuer); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProvider, err)
	}
	var m Metadata
	if err := c.getJSON(ctx, trimSlash(issuer)+"/.well-known/openid-configuration", &m); err != nil {
		return nil, err
	}
	// The document must name the issuer it was fetched for; a trailing
	// slash is all the configured value may differ by.
	if trimSlash(m.Issuer) != trimSlash(issuer) {
		return nil, fmt.Errorf("%w: the discovery document names the issuer %q, not %q", ErrProvider, m.Issuer, issuer)
	}
	for name, u := range map[string]string{
		"authorization_endpoint": m.AuthorizationEndpoint,
		"token_endpoint":         m.TokenEndpoint,
		"jwks_uri":               m.JWKSURI,
	} {
		if !endpointAllowed(u) {
			return nil, fmt.Errorf("%w: the discovery document's %s %q is not an https URL", ErrProvider, name, u)
		}
	}
	return &m, nil
}

// Check reads the issuer's discovery document and keys afresh, for an admin
// checking the configuration.
func (c *Client) Check(ctx context.Context, issuer string) (*Metadata, error) {
	m, err := c.fetchMetadata(ctx, issuer)
	if err != nil {
		return nil, err
	}
	keys, err := c.fetchKeys(ctx, m.JWKSURI)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: the provider publishes no signing key Delta Agent can use", ErrProvider)
	}
	now := c.now()
	c.mu.Lock()
	c.meta[issuer] = cachedMeta{m: m, at: now}
	c.keys[m.JWKSURI] = cachedKeys{keys: keys, at: now, fetched: now}
	c.mu.Unlock()
	return m, nil
}

func (c *Client) getJSON(ctx context.Context, u string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrProvider, err)
	}
	req.Header.Set("Accept", "application/json")
	return c.do(req, into)
}

func (c *Client) do(req *http.Request, into any) error {
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %v", ErrProvider, req.Method, req.URL.Redacted(), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrProvider, req.URL.Redacted(), err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("%w: %s: the answer is over 1 MiB", ErrProvider, req.URL.Redacted())
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error != "" {
			return fmt.Errorf("%w: %s answered %d %s: %s", ErrProvider, req.URL.Redacted(), resp.StatusCode, e.Error, e.Description)
		}
		return fmt.Errorf("%w: %s answered %d", ErrProvider, req.URL.Redacted(), resp.StatusCode)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("%w: %s: not JSON: %v", ErrProvider, req.URL.Redacted(), err)
	}
	return nil
}

var b64 = base64.RawURLEncoding

// Random returns n random bytes, base64url.
func Random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return b64.EncodeToString(b), nil
}

// Challenge is the S256 code challenge of a PKCE verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64.EncodeToString(sum[:])
}

// AuthRequest is one authorization request.
type AuthRequest struct {
	ClientID    string
	RedirectURI string
	Scopes      []string
	State       string
	Nonce       string
	Verifier    string
}

// AuthCodeURL is where the browser goes to sign in.
func AuthCodeURL(m *Metadata, r AuthRequest) string {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", r.ClientID)
	q.Set("redirect_uri", r.RedirectURI)
	q.Set("scope", strings.Join(r.Scopes, " "))
	q.Set("state", r.State)
	q.Set("nonce", r.Nonce)
	q.Set("code_challenge", Challenge(r.Verifier))
	q.Set("code_challenge_method", "S256")
	sep := "?"
	if strings.Contains(m.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	return m.AuthorizationEndpoint + sep + q.Encode()
}

// Exchange is a code to redeem at the token endpoint.
type Exchange struct {
	ClientID     string
	ClientSecret string
	Code         string
	RedirectURI  string
	Verifier     string
}

// ExchangeCode redeems the code and returns the raw ID token.
func (c *Client) ExchangeCode(ctx context.Context, m *Metadata, x Exchange) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", x.Code)
	form.Set("redirect_uri", x.RedirectURI)
	form.Set("code_verifier", x.Verifier)
	basic := false
	switch {
	case x.ClientSecret == "":
		form.Set("client_id", x.ClientID)
	case supportsOnlyPost(m.TokenAuthMethods):
		form.Set("client_id", x.ClientID)
		form.Set("client_secret", x.ClientSecret)
	default:
		basic = true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrProvider, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		// RFC 6749 2.3.1: both parts form-encoded before Basic.
		req.SetBasicAuth(url.QueryEscape(x.ClientID), url.QueryEscape(x.ClientSecret))
	}
	var tok struct {
		IDToken   string `json:"id_token"`
		TokenType string `json:"token_type"`
	}
	if err := c.do(req, &tok); err != nil {
		return "", err
	}
	if tok.IDToken == "" {
		return "", fmt.Errorf("%w: the token endpoint returned no id_token (is the openid scope allowed?)", ErrProvider)
	}
	return tok.IDToken, nil
}

func supportsOnlyPost(methods []string) bool {
	post, basic := false, len(methods) == 0
	for _, m := range methods {
		switch m {
		case "client_secret_post":
			post = true
		case "client_secret_basic":
			basic = true
		}
	}
	return post && !basic
}

// Claims are what Delta Agent reads from an ID token.
type Claims struct {
	Issuer            string
	Subject           string
	Email             string
	EmailVerified     bool
	Name              string
	PreferredUsername string
	// HostedDomain is Google's hd claim: the Workspace domain.
	HostedDomain string
	Groups       []string
}

// Verify is what an ID token must match.
type Verify struct {
	ClientID    string
	Nonce       string
	GroupsClaim string
}

// VerifyIDToken checks raw's signature against the provider's keys and its
// claims against v, and returns the claims.
func (c *Client) VerifyIDToken(ctx context.Context, m *Metadata, v Verify, raw string) (*Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: not a signed JWT", ErrToken)
	}
	headerJSON, err := b64.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: header encoding", ErrToken)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return nil, fmt.Errorf("%w: header", ErrToken)
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: signature encoding", ErrToken)
	}
	if _, ok := algorithms[header.Alg]; !ok {
		return nil, fmt.Errorf("%w: algorithm %q", ErrToken, header.Alg)
	}
	signed := []byte(parts[0] + "." + parts[1])
	if err := c.verifySignature(ctx, m.JWKSURI, header.Alg, header.Kid, signed, sig); err != nil {
		return nil, err
	}
	payload, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: payload encoding", ErrToken)
	}
	return checkClaims(payload, m.Issuer, v, c.now())
}

func checkClaims(payload []byte, issuer string, v Verify, now time.Time) (*Claims, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("%w: payload is not a JSON object", ErrToken)
	}
	str := func(name string) string {
		var s string
		_ = json.Unmarshal(raw[name], &s)
		return s
	}
	num := func(name string) (time.Time, bool) {
		var f float64
		if json.Unmarshal(raw[name], &f) != nil {
			return time.Time{}, false
		}
		return time.Unix(int64(f), 0), true
	}
	if str("iss") != issuer {
		return nil, fmt.Errorf("%w: issued by %q, not %q", ErrToken, str("iss"), issuer)
	}
	var aud []string
	if s := str("aud"); s != "" {
		aud = []string{s}
	} else if json.Unmarshal(raw["aud"], &aud) != nil {
		aud = nil
	}
	found := false
	for _, a := range aud {
		found = found || a == v.ClientID
	}
	if !found {
		return nil, fmt.Errorf("%w: not issued for this client", ErrToken)
	}
	if azp := str("azp"); (len(aud) > 1 || azp != "") && azp != v.ClientID {
		return nil, fmt.Errorf("%w: authorized party %q", ErrToken, azp)
	}
	exp, ok := num("exp")
	if !ok || !now.Before(exp.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: expired", ErrToken)
	}
	if iat, ok := num("iat"); ok && iat.After(now.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: issued in the future", ErrToken)
	}
	if nbf, ok := num("nbf"); ok && nbf.After(now.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: not valid yet", ErrToken)
	}
	if v.Nonce == "" || str("nonce") != v.Nonce {
		return nil, fmt.Errorf("%w: nonce", ErrToken)
	}
	c := &Claims{
		Issuer: str("iss"), Subject: str("sub"), Email: strings.ToLower(strings.TrimSpace(str("email"))),
		Name: str("name"), PreferredUsername: str("preferred_username"),
		HostedDomain: strings.ToLower(str("hd")),
	}
	if c.Subject == "" || len(c.Subject) > 255 {
		return nil, fmt.Errorf("%w: subject", ErrToken)
	}
	// Some providers send email_verified as the string "true".
	var verified any
	_ = json.Unmarshal(raw["email_verified"], &verified)
	c.EmailVerified = verified == true || verified == "true"
	claim := v.GroupsClaim
	if claim == "" {
		claim = "groups"
	}
	var groups []string
	if json.Unmarshal(raw[claim], &groups) != nil {
		var one string
		if json.Unmarshal(raw[claim], &one) == nil && one != "" {
			groups = []string{one}
		}
	}
	c.Groups = groups
	return c, nil
}

type algorithm struct {
	kty  string
	hash crypto.Hash
	pss  bool
	crv  string
}

var algorithms = map[string]algorithm{
	"RS256": {kty: "RSA", hash: crypto.SHA256},
	"RS384": {kty: "RSA", hash: crypto.SHA384},
	"RS512": {kty: "RSA", hash: crypto.SHA512},
	"PS256": {kty: "RSA", hash: crypto.SHA256, pss: true},
	"PS384": {kty: "RSA", hash: crypto.SHA384, pss: true},
	"PS512": {kty: "RSA", hash: crypto.SHA512, pss: true},
	"ES256": {kty: "EC", hash: crypto.SHA256, crv: "P-256"},
	"ES384": {kty: "EC", hash: crypto.SHA384, crv: "P-384"},
	"ES512": {kty: "EC", hash: crypto.SHA512, crv: "P-521"},
	"EdDSA": {kty: "OKP", crv: "Ed25519"},
}

type jwk struct {
	kid string
	kty string
	alg string
	crv string
	key crypto.PublicKey
}

func (c *Client) verifySignature(ctx context.Context, jwksURI, alg, kid string, signed, sig []byte) error {
	keys, err := c.keysFor(ctx, jwksURI, false)
	if err != nil {
		return err
	}
	if kid != "" && !hasKid(keys, kid) {
		// The provider may have rotated its keys.
		if fresh, err := c.keysFor(ctx, jwksURI, true); err == nil {
			keys = fresh
		}
	}
	a := algorithms[alg]
	for _, k := range keys {
		if (kid != "" && k.kid != kid) || k.kty != a.kty || (k.alg != "" && k.alg != alg) || (a.crv != "" && k.crv != a.crv) {
			continue
		}
		if verifyWith(a, k.key, signed, sig) {
			return nil
		}
	}
	return fmt.Errorf("%w: no key of the provider verifies the signature", ErrToken)
}

func hasKid(keys []jwk, kid string) bool {
	for _, k := range keys {
		if k.kid == kid {
			return true
		}
	}
	return false
}

func newHash(h crypto.Hash) hash.Hash {
	switch h {
	case crypto.SHA384:
		return sha512.New384()
	case crypto.SHA512:
		return sha512.New()
	}
	return sha256.New()
}

func verifyWith(a algorithm, key crypto.PublicKey, signed, sig []byte) bool {
	switch pub := key.(type) {
	case *rsa.PublicKey:
		h := newHash(a.hash)
		h.Write(signed)
		sum := h.Sum(nil)
		if a.pss {
			return rsa.VerifyPSS(pub, a.hash, sum, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
		}
		return rsa.VerifyPKCS1v15(pub, a.hash, sum, sig) == nil
	case *ecdsa.PublicKey:
		size := (pub.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		h := newHash(a.hash)
		h.Write(signed)
		r := new(big.Int).SetBytes(sig[:size])
		s := new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(pub, h.Sum(nil), r, s)
	case ed25519.PublicKey:
		return ed25519.Verify(pub, signed, sig)
	}
	return false
}

func (c *Client) keysFor(ctx context.Context, uri string, refresh bool) ([]jwk, error) {
	now := c.now()
	c.mu.Lock()
	cached, ok := c.keys[uri]
	c.mu.Unlock()
	if ok && !refresh && now.Sub(cached.at) < keysTTL {
		return cached.keys, nil
	}
	if ok && refresh && now.Sub(cached.fetched) < keysRefetch {
		return cached.keys, nil
	}
	keys, err := c.fetchKeys(ctx, uri)
	if err != nil {
		if ok {
			return cached.keys, nil
		}
		return nil, err
	}
	c.mu.Lock()
	c.keys[uri] = cachedKeys{keys: keys, at: now, fetched: now}
	c.mu.Unlock()
	return keys, nil
}

func (c *Client) fetchKeys(ctx context.Context, uri string) ([]jwk, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := c.getJSON(ctx, uri, &set); err != nil {
		return nil, err
	}
	out := make([]jwk, 0, len(set.Keys))
	for _, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		j := jwk{kid: k.Kid, kty: k.Kty, alg: k.Alg, crv: k.Crv}
		switch k.Kty {
		case "RSA":
			n, err1 := b64.DecodeString(k.N)
			e, err2 := b64.DecodeString(k.E)
			if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
				continue
			}
			pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
			if pub.N.BitLen() < 2048 || pub.E < 3 {
				continue
			}
			j.key = pub
		case "EC":
			var curve elliptic.Curve
			switch k.Crv {
			case "P-256":
				curve = elliptic.P256()
			case "P-384":
				curve = elliptic.P384()
			case "P-521":
				curve = elliptic.P521()
			default:
				continue
			}
			x, err1 := b64.DecodeString(k.X)
			y, err2 := b64.DecodeString(k.Y)
			size := (curve.Params().BitSize + 7) / 8
			if err1 != nil || err2 != nil || len(x) != size || len(y) != size {
				continue
			}
			pub, err := ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, x...), y...))
			if err != nil {
				continue
			}
			j.key = pub
		case "OKP":
			x, err := b64.DecodeString(k.X)
			if k.Crv != "Ed25519" || err != nil || len(x) != ed25519.PublicKeySize {
				continue
			}
			j.key = ed25519.PublicKey(x)
		default:
			continue
		}
		out = append(out, j)
	}
	return out, nil
}
