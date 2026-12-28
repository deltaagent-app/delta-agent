// Package webauthntest is a software authenticator for tests: it answers
// creation and request options the way a browser and a passkey would, so
// the relying-party code can be tested end to end without a browser.
package webauthntest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sort"

	"deltaagent.app/delta-agent/internal/webauthn"
)

// Authenticator holds one P-256 passkey per relying party it registered.
type Authenticator struct {
	// Origin is the page origin the "browser" reports in client data.
	Origin string
	// UV says whether it verifies the user (PIN, biometrics).
	UV bool
	// Counter makes it count signatures; false sends 0 like synced passkeys.
	Counter bool
	// PRF makes it support the PRF extension.
	PRF bool
	// PRFAtCreate makes it give the output with a new passkey already, as
	// some platform passkeys do; others only say they can.
	PRFAtCreate bool
	keys        map[string]*credential
}

type credential struct {
	id     []byte
	key    *ecdsa.PrivateKey
	user   []byte
	rpID   string
	signed uint32
	// secret is the credential's PRF secret; nil without the extension.
	secret []byte
}

// prf evaluates the extension for c and returns the JSON the browser reports,
// nil when it is not asked or not supported. It does so without user
// verification too, so a test can show such an output is not used.
func (c *credential) prf(in *webauthn.PRFInput) (json.RawMessage, error) {
	if in == nil || c.secret == nil {
		return nil, nil
	}
	eval := in.Eval
	if v, ok := in.EvalByCredential[webauthn.B64.EncodeToString(c.id)]; ok {
		eval = &v
	}
	if eval == nil {
		return nil, nil
	}
	input, err := webauthn.DecodeB64(eval.First)
	if err != nil {
		return nil, err
	}
	salt := sha256.Sum256(append([]byte("WebAuthn PRF\x00"), input...))
	m := hmac.New(sha256.New, c.secret)
	m.Write(salt[:])
	return mustJSON(map[string]any{"results": map[string]any{"first": webauthn.B64.EncodeToString(m.Sum(nil))}}), nil
}

// New returns an authenticator for pages at origin that verifies the user.
func New(origin string) *Authenticator {
	return &Authenticator{Origin: origin, UV: true, keys: map[string]*credential{}}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func (a *Authenticator) clientData(typ string, challenge string) []byte {
	return mustJSON(map[string]any{"type": typ, "challenge": challenge, "origin": a.Origin, "crossOrigin": false})
}

func (a *Authenticator) flags(attested bool) byte {
	f := byte(0x01) // UP
	if a.UV {
		f |= 0x04
	}
	if attested {
		f |= 0x40
	}
	return f
}

// Create answers creation options with a new credential, as the browser's
// credential.toJSON() would.
func (a *Authenticator) Create(opts webauthn.CreationOptions) (webauthn.RegistrationResponse, error) {
	var resp webauthn.RegistrationResponse
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return resp, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return resp, err
	}
	user, err := webauthn.DecodeB64(opts.User.ID)
	if err != nil {
		return resp, err
	}
	c := &credential{id: id, key: key, user: user, rpID: opts.RP.ID}
	if a.PRF && opts.Extensions.PRF != nil {
		c.secret = make([]byte, 32)
		if _, err := rand.Read(c.secret); err != nil {
			return resp, err
		}
		resp.ClientExtensionResults.PRF = mustJSON(map[string]any{"enabled": true})
		if a.PRFAtCreate {
			if resp.ClientExtensionResults.PRF, err = c.prf(opts.Extensions.PRF); err != nil {
				return resp, err
			}
		}
	}
	a.keys[webauthn.B64.EncodeToString(id)] = c

	pub, err := key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		return resp, err
	}
	cose := encode(map[any]any{
		int64(1): int64(2), int64(3): int64(-7), int64(-1): int64(1),
		int64(-2): pub[1:33], int64(-3): pub[33:65],
	})
	rpHash := sha256.Sum256([]byte(opts.RP.ID))
	var ad bytes.Buffer
	ad.Write(rpHash[:])
	ad.WriteByte(a.flags(true))
	_ = binary.Write(&ad, binary.BigEndian, uint32(0))
	ad.Write(make([]byte, 16)) // AAGUID
	_ = binary.Write(&ad, binary.BigEndian, uint16(len(id)))
	ad.Write(id)
	ad.Write(cose)
	att := encode(map[any]any{"fmt": "none", "attStmt": map[any]any{}, "authData": ad.Bytes()})

	enc := webauthn.B64.EncodeToString
	resp.ID, resp.RawID, resp.Type = enc(id), enc(id), "public-key"
	resp.Response.ClientDataJSON = enc(a.clientData("webauthn.create", opts.Challenge))
	resp.Response.AttestationObject = enc(att)
	resp.Response.Transports = []string{"internal"}
	return resp, nil
}

// Get answers request options with the first allowed credential it holds,
// or, with no allow list, the first it holds for the relying party.
func (a *Authenticator) Get(opts webauthn.RequestOptions) (webauthn.AssertionResponse, error) {
	var resp webauthn.AssertionResponse
	var c *credential
	if len(opts.AllowCredentials) > 0 {
		for _, d := range opts.AllowCredentials {
			if k, ok := a.keys[d.ID]; ok && k.rpID == opts.RPID {
				c = k
				break
			}
		}
	} else {
		ids := make([]string, 0, len(a.keys))
		for id := range a.keys {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if a.keys[id].rpID == opts.RPID {
				c = a.keys[id]
				break
			}
		}
	}
	if c == nil {
		return resp, fmt.Errorf("webauthntest: no credential for %q", opts.RPID)
	}
	if opts.Extensions != nil {
		prf, err := c.prf(opts.Extensions.PRF)
		if err != nil {
			return resp, err
		}
		resp.ClientExtensionResults.PRF = prf
	}
	if a.Counter {
		c.signed++
	}
	rpHash := sha256.Sum256([]byte(opts.RPID))
	var ad bytes.Buffer
	ad.Write(rpHash[:])
	ad.WriteByte(a.flags(false))
	_ = binary.Write(&ad, binary.BigEndian, c.signed)
	clientData := a.clientData("webauthn.get", opts.Challenge)
	sum := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte(nil), ad.Bytes()...), sum[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, c.key, digest[:])
	if err != nil {
		return resp, err
	}
	enc := webauthn.B64.EncodeToString
	resp.ID, resp.RawID, resp.Type = enc(c.id), enc(c.id), "public-key"
	resp.Response.ClientDataJSON = enc(clientData)
	resp.Response.AuthenticatorData = enc(ad.Bytes())
	resp.Response.Signature = enc(sig)
	resp.Response.UserHandle = enc(c.user)
	return resp, nil
}

// Encode is a minimal CBOR encoder for test fixtures: int64, []byte,
// string, bool, []any and map[any]any (keys sorted as CTAP2 canonical
// form wants: by encoded length, then bytes).
func Encode(v any) []byte { return encode(v) }

func encode(v any) []byte {
	var b bytes.Buffer
	write(&b, v)
	return b.Bytes()
}

func head(b *bytes.Buffer, major byte, n uint64) {
	switch {
	case n < 24:
		b.WriteByte(major<<5 | byte(n))
	case n <= 0xff:
		b.WriteByte(major<<5 | 24)
		b.WriteByte(byte(n))
	case n <= 0xffff:
		b.WriteByte(major<<5 | 25)
		_ = binary.Write(b, binary.BigEndian, uint16(n))
	case n <= 0xffffffff:
		b.WriteByte(major<<5 | 26)
		_ = binary.Write(b, binary.BigEndian, uint32(n))
	default:
		b.WriteByte(major<<5 | 27)
		_ = binary.Write(b, binary.BigEndian, n)
	}
}

func write(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case int:
		write(b, int64(x))
	case int64:
		if x >= 0 {
			head(b, 0, uint64(x))
		} else {
			head(b, 1, uint64(-1-x))
		}
	case []byte:
		head(b, 2, uint64(len(x)))
		b.Write(x)
	case string:
		head(b, 3, uint64(len(x)))
		b.WriteString(x)
	case bool:
		if x {
			b.WriteByte(0xf5)
		} else {
			b.WriteByte(0xf4)
		}
	case []any:
		head(b, 4, uint64(len(x)))
		for _, e := range x {
			write(b, e)
		}
	case map[any]any:
		type kv struct{ k, v []byte }
		pairs := make([]kv, 0, len(x))
		for k, val := range x {
			pairs = append(pairs, kv{encode(k), encode(val)})
		}
		sort.Slice(pairs, func(i, j int) bool {
			if len(pairs[i].k) != len(pairs[j].k) {
				return len(pairs[i].k) < len(pairs[j].k)
			}
			return bytes.Compare(pairs[i].k, pairs[j].k) < 0
		})
		head(b, 5, uint64(len(pairs)))
		for _, p := range pairs {
			b.Write(p.k)
			b.Write(p.v)
		}
	default:
		panic(fmt.Sprintf("webauthntest: cannot encode %T", v))
	}
}
