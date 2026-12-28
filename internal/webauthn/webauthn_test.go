package webauthn_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/webauthn"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

var site = webauthn.Site{Origin: "https://platform.example.test", RPID: "platform.example.test"}

func register(t *testing.T, a *webauthntest.Authenticator) (webauthn.Expect, *webauthn.Credential) {
	t.Helper()
	ch, err := webauthn.NewChallenge()
	if err != nil {
		t.Fatal(err)
	}
	user := webauthn.UserEntity{ID: webauthn.B64.EncodeToString([]byte("usr_1")), Name: "ada", DisplayName: "Ada"}
	opts := webauthn.NewCreationOptions(site, "Delta Agent", user, ch, nil)
	resp, err := a.Create(opts)
	if err != nil {
		t.Fatal(err)
	}
	e := webauthn.Expect{Site: site, Challenge: ch}
	cred, err := webauthn.VerifyRegistration(e, resp)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return e, cred
}

func assertion(t *testing.T, a *webauthntest.Authenticator, cred *webauthn.Credential, requireUV bool) (webauthn.Expect, webauthn.AssertionResponse) {
	t.Helper()
	ch, err := webauthn.NewChallenge()
	if err != nil {
		t.Fatal(err)
	}
	allow := []webauthn.CredentialDescriptor{webauthn.Descriptor(cred.ID, nil)}
	resp, err := a.Get(webauthn.NewRequestOptions(site, ch, allow, requireUV))
	if err != nil {
		t.Fatal(err)
	}
	return webauthn.Expect{Site: site, Challenge: ch, RequireUV: requireUV}, resp
}

func TestRegisterAndSignIn(t *testing.T) {
	a := webauthntest.New(site.Origin)
	_, cred := register(t, a)
	if cred.Algorithm != webauthn.AlgES256 || !cred.UserVerified || len(cred.ID) != 16 {
		t.Fatalf("credential = %+v", cred)
	}
	e, resp := assertion(t, a, cred, true)
	got, err := webauthn.VerifyAssertion(e, cred.PublicKey, 0, resp)
	if err != nil {
		t.Fatalf("assertion: %v", err)
	}
	if !got.UserVerified || got.SignCount != 0 {
		t.Fatalf("assertion = %+v", got)
	}
	handle, err := resp.UserHandle()
	if err != nil || string(handle) != "usr_1" {
		t.Fatalf("user handle = %q, %v", handle, err)
	}
}

func TestRefusals(t *testing.T) {
	a := webauthntest.New(site.Origin)
	_, cred := register(t, a)

	cases := map[string]func(e *webauthn.Expect, r *webauthn.AssertionResponse){
		"other challenge": func(e *webauthn.Expect, _ *webauthn.AssertionResponse) { e.Challenge = []byte("not the challenge") },
		"other origin": func(e *webauthn.Expect, _ *webauthn.AssertionResponse) {
			e.Site.Origin = "https://evil.example.test"
		},
		"other relying party": func(e *webauthn.Expect, _ *webauthn.AssertionResponse) {
			e.Site = webauthn.Site{Origin: site.Origin, RPID: "example.test"}
		},
		"bad signature": func(_ *webauthn.Expect, r *webauthn.AssertionResponse) {
			sig, _ := webauthn.DecodeB64(r.Response.Signature)
			sig[len(sig)-1] ^= 1
			r.Response.Signature = webauthn.B64.EncodeToString(sig)
		},
		"registration as assertion": func(_ *webauthn.Expect, r *webauthn.AssertionResponse) {
			cd, _ := webauthn.DecodeB64(r.Response.ClientDataJSON)
			r.Response.ClientDataJSON = webauthn.B64.EncodeToString([]byte(strings.Replace(string(cd), "webauthn.get", "webauthn.create", 1)))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e, resp := assertion(t, a, cred, false)
			mutate(&e, &resp)
			if _, err := webauthn.VerifyAssertion(e, cred.PublicKey, 0, resp); !errors.Is(err, webauthn.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}

	t.Run("user verification required", func(t *testing.T) {
		a.UV = false
		defer func() { a.UV = true }()
		e, resp := assertion(t, a, cred, true)
		if _, err := webauthn.VerifyAssertion(e, cred.PublicKey, 0, resp); !errors.Is(err, webauthn.ErrInvalid) {
			t.Fatalf("err = %v", err)
		}
		e.RequireUV = false
		if _, err := webauthn.VerifyAssertion(e, cred.PublicKey, 0, resp); err != nil {
			t.Fatalf("presence alone, as a second factor: %v", err)
		}
	})

	t.Run("counter", func(t *testing.T) {
		a.Counter = true
		defer func() { a.Counter = false }()
		e, resp := assertion(t, a, cred, false)
		got, err := webauthn.VerifyAssertion(e, cred.PublicKey, 0, resp)
		if err != nil || got.SignCount != 1 {
			t.Fatalf("first: %+v %v", got, err)
		}
		e, resp = assertion(t, a, cred, false)
		if _, err := webauthn.VerifyAssertion(e, cred.PublicKey, 5, resp); !errors.Is(err, webauthn.ErrSignCount) {
			t.Fatalf("a counter behind the stored one: %v", err)
		}
	})

	t.Run("registration challenge", func(t *testing.T) {
		ch, _ := webauthn.NewChallenge()
		user := webauthn.UserEntity{ID: webauthn.B64.EncodeToString([]byte("u")), Name: "u", DisplayName: "u"}
		resp, err := a.Create(webauthn.NewCreationOptions(site, "Delta Agent", user, ch, nil))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := webauthn.VerifyRegistration(webauthn.Expect{Site: site, Challenge: []byte("x")}, resp); !errors.Is(err, webauthn.ErrInvalid) {
			t.Fatalf("err = %v", err)
		}
		resp.RawID = webauthn.B64.EncodeToString([]byte("another id"))
		if _, err := webauthn.VerifyRegistration(webauthn.Expect{Site: site, Challenge: ch}, resp); !errors.Is(err, webauthn.ErrInvalid) {
			t.Fatalf("id and rawId differ: %v", err)
		}
	})
}

func TestRelyingParty(t *testing.T) {
	for origin, want := range map[string]string{
		"https://platform.example.test":      "platform.example.test",
		"https://Platform.Example.Test:8443": "platform.example.test",
		"http://localhost:8789":              "localhost",
		"http://app.localhost:8789":          "app.localhost",
		"http://127.0.0.1:8789":              "",
		"https://[::1]:8789":                 "",
		"http://box.tailnet.test:8789":       "",
		"ftp://example.test":                 "",
		"not a url":                          "",
	} {
		got, ok := webauthn.RelyingParty(origin)
		if got != want || ok != (want != "") {
			t.Errorf("RelyingParty(%q) = %q, %v; want %q", origin, got, ok, want)
		}
	}
}

func TestOtherKeyTypes(t *testing.T) {
	signed := []byte("authenticator data and client data hash")

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cose := webauthntest.Encode(map[any]any{int64(1): int64(1), int64(3): int64(-8), int64(-1): int64(6), int64(-2): []byte(pub)})
	alg, key, err := webauthn.ParsePublicKey(cose)
	if err != nil || alg != webauthn.AlgEdDSA {
		t.Fatalf("Ed25519: %v %v", alg, err)
	}
	if !ed25519.Verify(key.(ed25519.PublicKey), signed, ed25519.Sign(priv, signed)) {
		t.Fatal("Ed25519 key does not verify")
	}

	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cose = webauthntest.Encode(map[any]any{int64(1): int64(3), int64(3): int64(-257),
		int64(-1): rk.N.Bytes(), int64(-2): big.NewInt(int64(rk.E)).Bytes()})
	if alg, _, err := webauthn.ParsePublicKey(cose); err != nil || alg != webauthn.AlgRS256 {
		t.Fatalf("RS256: %v %v", alg, err)
	}

	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	cose = webauthntest.Encode(map[any]any{int64(1): int64(3), int64(3): int64(-257),
		int64(-1): small.N.Bytes(), int64(-2): big.NewInt(int64(small.E)).Bytes()})
	if _, _, err := webauthn.ParsePublicKey(cose); err == nil {
		t.Fatal("a 1024-bit RSA key was accepted")
	}
	sum := sha256.Sum256([]byte("x"))
	cose = webauthntest.Encode(map[any]any{int64(1): int64(2), int64(3): int64(-7), int64(-1): int64(1),
		int64(-2): sum[:], int64(-3): sum[:]})
	if _, _, err := webauthn.ParsePublicKey(cose); err == nil {
		t.Fatal("a point off the curve was accepted")
	}
}

func TestMalformedCBOR(t *testing.T) {
	for name, b := range map[string][]byte{
		"empty":            {},
		"truncated":        {0x58, 0x05, 1, 2},
		"indefinite":       {0x5f, 0x41, 0x00, 0xff},
		"huge array":       {0x9b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"trailing":         append(webauthntest.Encode(map[any]any{int64(1): int64(2)}), 0),
		"float key":        {0xa1, 0xf9, 0x3c, 0x00, 0x01},
		"duplicate keys":   {0xa2, 0x01, 0x01, 0x01, 0x02},
		"deep":             []byte(strings.Repeat("\x81", 40) + "\x01"),
		"not a map at all": webauthntest.Encode("text"),
	} {
		if _, _, err := webauthn.ParsePublicKey(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Browsers' parse*OptionsFromJSON refuse a null list: an empty one is [].
func TestOptionsNeverSendNullLists(t *testing.T) {
	site := webauthn.Site{Origin: "http://localhost:8789", RPID: "localhost"}
	for name, v := range map[string]any{
		"request":  webauthn.NewRequestOptions(site, []byte("0123456789abcdef"), nil, true),
		"creation": webauthn.NewCreationOptions(site, "Delta Agent", webauthn.UserEntity{ID: "dQ", Name: "ada", DisplayName: "Ada"}, []byte("0123456789abcdef"), nil),
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "null") {
			t.Errorf("%s options = %s", name, b)
		}
	}
}

// The PRF extension gives the same 32 bytes at every assertion, another
// passkey's differ, and an answer in any other shape is no output rather
// than an error.
func TestPRF(t *testing.T) {
	a := webauthntest.New(site.Origin)
	a.PRF = true
	user := webauthn.UserEntity{ID: webauthn.B64.EncodeToString([]byte("usr_1")), Name: "ada"}
	create := func() webauthn.RegistrationResponse {
		t.Helper()
		resp, err := a.Create(webauthn.NewCreationOptions(site, "Delta Agent", user, []byte("c"), nil))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	get := func(opts webauthn.RequestOptions) webauthn.AssertionResponse {
		t.Helper()
		resp, err := a.Get(opts)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	first := create()
	if got := first.PRF(); !got.Enabled || got.Output != nil {
		t.Fatalf("a new passkey = %+v", got)
	}
	id, err := webauthn.DecodeB64(first.RawID)
	if err != nil {
		t.Fatal(err)
	}
	opts := webauthn.NewRequestOptions(site, []byte("c"), []webauthn.CredentialDescriptor{webauthn.Descriptor(id, nil)}, true)
	if out := get(opts).PRF(); out != nil {
		t.Fatalf("an output nobody asked for: %x", out)
	}
	opts.AskPRF()
	one := get(opts).PRF()
	if len(one) != webauthn.PRFSize || !bytes.Equal(one, get(opts).PRF()) {
		t.Fatalf("outputs differ or are short: %x", one)
	}
	byID := opts
	byID.AskPRFOf([][]byte{id})
	if !bytes.Equal(one, get(byID).PRF()) {
		t.Fatal("the same passkey asked by its id gives another output")
	}

	a.PRFAtCreate = true
	second := create()
	secondID, _ := webauthn.DecodeB64(second.RawID)
	opts.AllowCredentials = []webauthn.CredentialDescriptor{webauthn.Descriptor(secondID, nil)}
	if got := second.PRF(); !got.Enabled || bytes.Equal(got.Output, one) || !bytes.Equal(got.Output, get(opts).PRF()) {
		t.Fatalf("an output at creation = %+v", got)
	}
	byID.AllowCredentials = opts.AllowCredentials
	if out := get(byID).PRF(); out != nil {
		t.Fatalf("a passkey that was not asked answered: %x", out)
	}

	for _, raw := range []string{`null`, `{}`, `"x"`, `{"results":{}}`, `{"results":{"first":{}}}`, `{"results":{"first":"AQID"}}`} {
		var resp webauthn.AssertionResponse
		body := `{"id":"AQ","rawId":"AQ","type":"public-key","response":{},"clientExtensionResults":{"prf":` + raw + `}}`
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("prf %s: %v", raw, err)
		}
		if out := resp.PRF(); out != nil {
			t.Fatalf("prf %s = %x", raw, out)
		}
	}
}
