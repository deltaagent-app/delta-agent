package oidc_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/oidc"
	"deltaagent.app/delta-agent/internal/oidc/oidctest"
)

const redirect = "http://localhost:8789/api/auth/oidc/callback"

// signIn runs one authorization against p and returns the verified claims.
func signIn(t *testing.T, p *oidctest.Provider, secret string) (*oidc.Claims, error) {
	t.Helper()
	ctx := context.Background()
	c := oidc.NewClient(p.Client())
	m, err := c.Discover(ctx, p.Issuer)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	state, _ := oidc.Random(16)
	nonce, _ := oidc.Random(16)
	verifier, _ := oidc.Random(32)
	back, err := p.Authorize(oidc.AuthCodeURL(m, oidc.AuthRequest{
		ClientID: p.ClientID, RedirectURI: redirect, Scopes: []string{"openid", "email"},
		State: state, Nonce: nonce, Verifier: verifier,
	}))
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(back)
	if u.Query().Get("state") != state {
		t.Fatalf("state = %q", u.Query().Get("state"))
	}
	if e := u.Query().Get("error"); e != "" {
		return nil, errors.New(e)
	}
	raw, err := c.ExchangeCode(ctx, m, oidc.Exchange{
		ClientID: p.ClientID, ClientSecret: secret, Code: u.Query().Get("code"),
		RedirectURI: redirect, Verifier: verifier,
	})
	if err != nil {
		return nil, err
	}
	return c.VerifyIDToken(ctx, m, oidc.Verify{ClientID: p.ClientID, Nonce: nonce}, raw)
}

func TestCodeFlow(t *testing.T) {
	p := oidctest.New("platform", "s3cret")
	defer p.Close()
	p.Next = map[string]any{"sub": "42", "email": "Ada@Example.Test", "email_verified": "true",
		"name": "Ada", "groups": []string{"eng", "ops"}}
	c, err := signIn(t, p, "s3cret")
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if c.Subject != "42" || c.Email != "ada@example.test" || !c.EmailVerified || c.Name != "Ada" ||
		strings.Join(c.Groups, ",") != "eng,ops" {
		t.Fatalf("claims = %+v", c)
	}

	if _, err := signIn(t, p, "wrong"); !errors.Is(err, oidc.ErrProvider) {
		t.Fatalf("a wrong client secret: %v", err)
	}
}

func TestPublicClient(t *testing.T) {
	p := oidctest.New("platform", "")
	defer p.Close()
	p.Next = map[string]any{"sub": "7"}
	if c, err := signIn(t, p, ""); err != nil || c.Subject != "7" || c.EmailVerified {
		t.Fatalf("public client: %+v %v", c, err)
	}
}

func TestTokenChecks(t *testing.T) {
	p := oidctest.New("platform", "")
	defer p.Close()
	p.Next = map[string]any{"sub": "1"}
	for name, tamper := range map[string]func(map[string]any){
		"other audience":  func(c map[string]any) { c["aud"] = "someone-else" },
		"other issuer":    func(c map[string]any) { c["iss"] = "https://evil.example.test" },
		"expired":         func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
		"replayed nonce":  func(c map[string]any) { c["nonce"] = "an old one" },
		"no subject":      func(c map[string]any) { delete(c, "sub") },
		"two audiences":   func(c map[string]any) { c["aud"] = []string{"platform", "other"} },
		"another azp":     func(c map[string]any) { c["azp"] = "other" },
		"future iat":      func(c map[string]any) { c["iat"] = time.Now().Add(time.Hour).Unix() },
		"not yet valid":   func(c map[string]any) { c["nbf"] = time.Now().Add(time.Hour).Unix() },
		"missing expiry":  func(c map[string]any) { delete(c, "exp") },
		"no nonce at all": func(c map[string]any) { delete(c, "nonce") },
	} {
		t.Run(name, func(t *testing.T) {
			p.Tamper = tamper
			defer func() { p.Tamper = nil }()
			if _, err := signIn(t, p, ""); !errors.Is(err, oidc.ErrToken) {
				t.Fatalf("err = %v, want ErrToken", err)
			}
		})
	}
}

func TestForgedSignatures(t *testing.T) {
	p := oidctest.New("platform", "")
	defer p.Close()
	other := oidctest.New("platform", "")
	defer other.Close()
	ctx := context.Background()
	c := oidc.NewClient(p.Client())
	m, err := c.Discover(ctx, p.Issuer)
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": p.Issuer, "aud": "platform", "sub": "1", "nonce": "n",
		"exp": time.Now().Add(time.Minute).Unix()}
	v := oidc.Verify{ClientID: "platform", Nonce: "n"}
	if _, err := c.VerifyIDToken(ctx, m, v, p.Sign(claims)); err != nil {
		t.Fatalf("a good token: %v", err)
	}
	if _, err := c.VerifyIDToken(ctx, m, v, other.Sign(claims)); !errors.Is(err, oidc.ErrToken) {
		t.Fatalf("signed by another key: %v", err)
	}
	parts := strings.Split(p.Sign(claims), ".")
	none := "eyJhbGciOiJub25lIn0." + parts[1] + "."
	if _, err := c.VerifyIDToken(ctx, m, v, none); !errors.Is(err, oidc.ErrToken) {
		t.Fatalf("alg none: %v", err)
	}
	hs := "eyJhbGciOiJIUzI1NiJ9." + parts[1] + "." + parts[2]
	if _, err := c.VerifyIDToken(ctx, m, v, hs); !errors.Is(err, oidc.ErrToken) {
		t.Fatalf("HS256: %v", err)
	}
}

func TestCheckIssuer(t *testing.T) {
	for issuer, ok := range map[string]bool{
		"https://accounts.example.test":       true,
		"https://example.test/realms/team":    true,
		"http://localhost:8080/realms/x":      true,
		"http://127.0.0.1:5556/dex":           true,
		"http://idp.example.test":             false,
		"https://example.test/?q=1":           false,
		"ftp://example.test":                  false,
		"":                                    false,
		"https://user:pw@example.test/issuer": false,
	} {
		if err := oidc.CheckIssuer(issuer); (err == nil) != ok {
			t.Errorf("CheckIssuer(%q) = %v", issuer, err)
		}
	}
}

func TestDiscoveryMustNameIssuer(t *testing.T) {
	p := oidctest.New("platform", "")
	defer p.Close()
	c := oidc.NewClient(p.Client())
	if _, err := c.Discover(context.Background(), p.Issuer+"/"); err != nil {
		t.Fatalf("a trailing slash: %v", err)
	}
	if _, err := c.Check(context.Background(), p.Issuer+"/other"); !errors.Is(err, oidc.ErrProvider) {
		t.Fatalf("another path: %v", err)
	}
	if m, err := c.Check(context.Background(), p.Issuer); err != nil || m.TokenEndpoint == "" {
		t.Fatalf("check: %v", err)
	}
}
