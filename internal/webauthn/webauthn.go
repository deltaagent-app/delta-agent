// Package webauthn is the relying-party side of passkeys (WebAuthn Level 3)
// that Delta Agent needs: registration and assertion checks, the options the
// browser is given, and the COSE keys it stores. It is stdlib only and keeps
// no state: challenges and credentials are the caller's.
//
// Attestation is not verified: Delta Agent asks for "none" and trusts no
// authenticator model, so a credential is only a public key bound to the
// site. What is checked is what makes a passkey worth having: the client data
// names this origin and challenge, the authenticator data names this
// relying party, the user was present (and verified, when asked), and an
// assertion is signed by the registered key.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"strings"
)

// COSE algorithms Delta Agent accepts, most preferred first.
const (
	AlgES256 int64 = -7
	AlgEdDSA int64 = -8
	AlgRS256 int64 = -257
)

// Algorithms is the pubKeyCredParams order offered at registration.
var Algorithms = []int64{AlgES256, AlgEdDSA, AlgRS256}

// Authenticator data flags.
const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible
	flagBS = 0x10 // backed up
	flagAT = 0x40 // attested credential data included
	flagED = 0x80 // extension data included
)

// ChallengeSize is how many random bytes a challenge holds.
const ChallengeSize = 32

// Timeout is the ceremony timeout given to the browser, in milliseconds.
const Timeout = 5 * 60 * 1000

// ErrInvalid reports a credential that fails a check. Its message says which,
// for the log; the person is told only that the passkey was not accepted.
var ErrInvalid = errors.New("webauthn: credential refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// B64 is the base64url encoding without padding WebAuthn's JSON forms use.
var B64 = base64.RawURLEncoding

// DecodeB64 decodes base64url with or without padding.
func DecodeB64(s string) ([]byte, error) {
	return B64.DecodeString(strings.TrimRight(s, "="))
}

// NewChallenge returns a fresh random challenge.
func NewChallenge() ([]byte, error) {
	b := make([]byte, ChallengeSize)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// RelyingParty returns the relying party id for a page at origin: its host
// name. ok is false where a browser holds no passkey: an IP address, or a
// page that is not a secure context (plain http beyond localhost).
func RelyingParty(origin string) (rpID string, ok bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || net.ParseIP(host) != nil {
		return "", false
	}
	localhost := host == "localhost" || strings.HasSuffix(host, ".localhost")
	switch u.Scheme {
	case "https":
	case "http":
		if !localhost {
			return "", false
		}
	default:
		return "", false
	}
	return host, true
}

// Site is where a ceremony runs: the page's exact origin and its relying
// party id.
type Site struct {
	Origin string
	RPID   string
}

// CredentialDescriptor names a credential in allow and exclude lists.
type CredentialDescriptor struct {
	Type       string   `json:"type"`
	ID         string   `json:"id"`
	Transports []string `json:"transports,omitempty"`
}

// Descriptor names the credential id for an allow or exclude list.
func Descriptor(id []byte, transports []string) CredentialDescriptor {
	return CredentialDescriptor{Type: "public-key", ID: B64.EncodeToString(id), Transports: transports}
}

// CreationOptions is PublicKeyCredentialCreationOptionsJSON.
type CreationOptions struct {
	RP                     RPEntity               `json:"rp"`
	User                   UserEntity             `json:"user"`
	Challenge              string                 `json:"challenge"`
	PubKeyCredParams       []CredParam            `json:"pubKeyCredParams"`
	Timeout                int                    `json:"timeout"`
	ExcludeCredentials     []CredentialDescriptor `json:"excludeCredentials"`
	AuthenticatorSelection AuthenticatorSelection `json:"authenticatorSelection"`
	Attestation            string                 `json:"attestation"`
	Extensions             CreationExtensions     `json:"extensions"`
}

// CreationExtensions are the extensions asked for with a new passkey.
type CreationExtensions struct {
	CredProps bool      `json:"credProps"`
	PRF       *PRFInput `json:"prf,omitempty"`
}

// RPEntity names the relying party.
type RPEntity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserEntity names the account a passkey is made for. ID is the user
// handle, base64url: an opaque id, never a name or an email.
type UserEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// CredParam offers one algorithm.
type CredParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// AuthenticatorSelection asks for a discoverable credential when the
// authenticator can make one.
type AuthenticatorSelection struct {
	ResidentKey        string `json:"residentKey"`
	RequireResidentKey bool   `json:"requireResidentKey"`
	UserVerification   string `json:"userVerification"`
}

// NewCreationOptions builds registration options for user at site.
func NewCreationOptions(site Site, rpName string, user UserEntity, challenge []byte, exclude []CredentialDescriptor) CreationOptions {
	params := make([]CredParam, len(Algorithms))
	for i, alg := range Algorithms {
		params[i] = CredParam{Type: "public-key", Alg: alg}
	}
	if exclude == nil {
		exclude = []CredentialDescriptor{}
	}
	return CreationOptions{
		RP:                 RPEntity{ID: site.RPID, Name: rpName},
		User:               user,
		Challenge:          B64.EncodeToString(challenge),
		PubKeyCredParams:   params,
		Timeout:            Timeout,
		ExcludeCredentials: exclude,
		AuthenticatorSelection: AuthenticatorSelection{
			ResidentKey: "preferred", UserVerification: "preferred",
		},
		Attestation: "none",
		// Asked at creation, because a security key only gives a passkey the
		// secret the extension needs when it is made.
		Extensions: CreationExtensions{CredProps: true, PRF: prfEval()},
	}
}

// RequestOptions is PublicKeyCredentialRequestOptionsJSON.
type RequestOptions struct {
	Challenge        string                 `json:"challenge"`
	Timeout          int                    `json:"timeout"`
	RPID             string                 `json:"rpId"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials"`
	UserVerification string                 `json:"userVerification"`
	Extensions       *RequestExtensions     `json:"extensions,omitempty"`
}

// RequestExtensions are the extensions asked for with an assertion.
type RequestExtensions struct {
	PRF *PRFInput `json:"prf,omitempty"`
}

// AskPRF asks whichever passkey answers for its PRF output. The extension
// makes the authenticator verify its user, so only options that require that
// anyway ask every passkey.
func (o *RequestOptions) AskPRF() { o.Extensions = &RequestExtensions{PRF: prfEval()} }

// AskPRFOf asks for the PRF output only when one of ids answers; every id
// must be in AllowCredentials. Other passkeys are asked for nothing more.
func (o *RequestOptions) AskPRFOf(ids [][]byte) {
	if len(ids) == 0 {
		return
	}
	by := make(map[string]PRFValues, len(ids))
	for _, id := range ids {
		by[B64.EncodeToString(id)] = PRFValues{First: prfInput}
	}
	o.Extensions = &RequestExtensions{PRF: &PRFInput{EvalByCredential: by}}
}

// The PRF extension (WebAuthn Level 3, over CTAP's hmac-secret): the
// authenticator computes a keyed hash of an input with a secret it keeps per
// credential, after verifying its user. The output is the same every time
// and nobody without the authenticator can compute it, so it can wrap a key.
// The browser reports it outside the signed data: it proves nothing about
// who sent it, it only opens what it was used to wrap.

// PRFSize is the length of a PRF output.
const PRFSize = 32

// prfInput is the input every ceremony evaluates, base64url. It is no
// secret, and it is the same for every account: a sign-in without a username
// does not know whose passkey will answer. Changing it changes every output,
// so every secret wrapped with one stops opening.
var prfInput = func() string {
	sum := sha256.Sum256([]byte("platform-secrets-key/passkey-prf/v1"))
	return B64.EncodeToString(sum[:])
}()

// PRFInput is AuthenticationExtensionsPRFInputsJSON.
type PRFInput struct {
	Eval             *PRFValues           `json:"eval,omitempty"`
	EvalByCredential map[string]PRFValues `json:"evalByCredential,omitempty"`
}

// PRFValues are the extension's inputs or outputs, base64url.
type PRFValues struct {
	First string `json:"first"`
}

func prfEval() *PRFInput { return &PRFInput{Eval: &PRFValues{First: prfInput}} }

// PRFResult is the browser's answer to the extension.
type PRFResult struct {
	// Enabled says a new passkey can be asked for an output.
	Enabled bool
	// Output is the PRF output, nil when the browser gave none. A new
	// passkey often gives none until its first assertion.
	Output []byte
}

// parsePRF reads the extension's result. It is forgiving: a browser or
// password manager that reports it in a shape of its own gave no output,
// which is no reason to refuse the passkey.
func parsePRF(raw json.RawMessage) PRFResult {
	var enabled struct {
		Enabled bool `json:"enabled"`
	}
	var results struct {
		Results PRFValues `json:"results"`
	}
	var r PRFResult
	if len(raw) == 0 {
		return r
	}
	if json.Unmarshal(raw, &enabled) == nil {
		r.Enabled = enabled.Enabled
	}
	if json.Unmarshal(raw, &results) == nil {
		if out, err := DecodeB64(results.Results.First); err == nil && len(out) == PRFSize {
			r.Enabled, r.Output = true, out
		}
	}
	return r
}

// NewRequestOptions builds assertion options. An empty allow list lets the
// browser offer any passkey it holds for the site; requireUV asks for the
// PIN or biometrics a passwordless sign-in needs.
func NewRequestOptions(site Site, challenge []byte, allow []CredentialDescriptor, requireUV bool) RequestOptions {
	uv := "preferred"
	if requireUV {
		uv = "required"
	}
	if allow == nil {
		allow = []CredentialDescriptor{}
	}
	return RequestOptions{
		Challenge: B64.EncodeToString(challenge), Timeout: Timeout, RPID: site.RPID,
		AllowCredentials: allow, UserVerification: uv,
	}
}

// RegistrationResponse is the browser's RegistrationResponseJSON.
type RegistrationResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string   `json:"clientDataJSON"`
		AttestationObject string   `json:"attestationObject"`
		Transports        []string `json:"transports"`
	} `json:"response"`
	ClientExtensionResults struct {
		CredProps *struct {
			RK *bool `json:"rk"`
		} `json:"credProps"`
		PRF json.RawMessage `json:"prf,omitempty"`
	} `json:"clientExtensionResults"`
}

// PRF returns the new passkey's answer to the PRF extension.
func (r RegistrationResponse) PRF() PRFResult { return parsePRF(r.ClientExtensionResults.PRF) }

// AssertionResponse is the browser's AuthenticationResponseJSON.
type AssertionResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"userHandle"`
	} `json:"response"`
	ClientExtensionResults struct {
		PRF json.RawMessage `json:"prf,omitempty"`
	} `json:"clientExtensionResults"`
}

// PRF returns the passkey's PRF output, nil when it gave none.
func (a AssertionResponse) PRF() []byte { return parsePRF(a.ClientExtensionResults.PRF).Output }

// CredentialID returns the response's raw credential id. id and rawId must
// agree.
func credentialID(id, rawID, typ string) ([]byte, error) {
	if typ != "public-key" {
		return nil, refuse("type %q", typ)
	}
	raw, err := DecodeB64(rawID)
	if err != nil || len(raw) == 0 || len(raw) > 1023 {
		return nil, refuse("rawId")
	}
	if byID, err := DecodeB64(id); err != nil || !bytes.Equal(byID, raw) {
		return nil, refuse("id and rawId differ")
	}
	return raw, nil
}

// CredentialID returns the assertion's raw credential id.
func (a AssertionResponse) CredentialID() ([]byte, error) {
	return credentialID(a.ID, a.RawID, a.Type)
}

// UserHandle returns the assertion's user handle; nil when absent.
func (a AssertionResponse) UserHandle() ([]byte, error) {
	if a.Response.UserHandle == "" {
		return nil, nil
	}
	h, err := DecodeB64(a.Response.UserHandle)
	if err != nil {
		return nil, refuse("userHandle")
	}
	return h, nil
}

// Expect is what a ceremony must show.
type Expect struct {
	Site      Site
	Challenge []byte
	// RequireUV refuses a response without user verification.
	RequireUV bool
}

// Credential is a verified new passkey.
type Credential struct {
	ID []byte
	// PublicKey is the COSE_Key as the authenticator encoded it.
	PublicKey      []byte
	Algorithm      int64
	SignCount      uint32
	AAGUID         []byte
	UserVerified   bool
	BackupEligible bool
	BackedUp       bool
	// Discoverable is the credProps extension's answer; nil when the
	// browser did not say.
	Discoverable *bool
	Transports   []string
}

// VerifyRegistration checks a registration response against e and returns
// the new credential.
func VerifyRegistration(e Expect, resp RegistrationResponse) (*Credential, error) {
	rawID, err := credentialID(resp.ID, resp.RawID, resp.Type)
	if err != nil {
		return nil, err
	}
	clientData, err := DecodeB64(resp.Response.ClientDataJSON)
	if err != nil {
		return nil, refuse("clientDataJSON")
	}
	if err := checkClientData(clientData, "webauthn.create", e); err != nil {
		return nil, err
	}
	attObj, err := DecodeB64(resp.Response.AttestationObject)
	if err != nil {
		return nil, refuse("attestationObject")
	}
	v, n, err := decodeCBOR(attObj)
	if err != nil || n != len(attObj) {
		return nil, refuse("attestation object is not one CBOR map")
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, refuse("attestation object is not a map")
	}
	if _, ok := m["fmt"].(string); !ok {
		return nil, refuse("attestation format")
	}
	authBytes, ok := m["authData"].([]byte)
	if !ok {
		return nil, refuse("authData")
	}
	ad, err := parseAuthData(authBytes)
	if err != nil {
		return nil, err
	}
	if err := checkAuthData(ad, e); err != nil {
		return nil, err
	}
	if ad.flags&flagAT == 0 || ad.credentialID == nil {
		return nil, refuse("no attested credential data")
	}
	if !bytes.Equal(ad.credentialID, rawID) {
		return nil, refuse("credential id differs from the attested one")
	}
	alg, _, err := ParsePublicKey(ad.publicKey)
	if err != nil {
		return nil, err
	}
	c := &Credential{
		ID: rawID, PublicKey: ad.publicKey, Algorithm: alg, SignCount: ad.signCount,
		AAGUID: ad.aaguid, UserVerified: ad.flags&flagUV != 0,
		BackupEligible: ad.flags&flagBE != 0, BackedUp: ad.flags&flagBS != 0,
		Transports: cleanTransports(resp.Response.Transports),
	}
	if p := resp.ClientExtensionResults.CredProps; p != nil && p.RK != nil {
		rk := *p.RK
		c.Discoverable = &rk
	}
	return c, nil
}

func cleanTransports(in []string) []string {
	out := make([]string, 0, len(in))
	for _, t := range in {
		switch t {
		case "usb", "nfc", "ble", "internal", "hybrid", "smart-card":
			out = append(out, t)
		}
	}
	return out
}

// Assertion is a verified sign-in.
type Assertion struct {
	SignCount    uint32
	UserVerified bool
	BackedUp     bool
}

// ErrSignCount reports an assertion whose signature counter did not move
// forward: the credential may have been cloned.
var ErrSignCount = fmt.Errorf("%w: the signature counter went backwards", ErrInvalid)

// VerifyAssertion checks an assertion against e, made with the stored COSE
// publicKey whose counter stood at storedCount.
func VerifyAssertion(e Expect, publicKey []byte, storedCount uint32, resp AssertionResponse) (*Assertion, error) {
	clientData, err := DecodeB64(resp.Response.ClientDataJSON)
	if err != nil {
		return nil, refuse("clientDataJSON")
	}
	if err := checkClientData(clientData, "webauthn.get", e); err != nil {
		return nil, err
	}
	authBytes, err := DecodeB64(resp.Response.AuthenticatorData)
	if err != nil {
		return nil, refuse("authenticatorData")
	}
	sig, err := DecodeB64(resp.Response.Signature)
	if err != nil || len(sig) == 0 {
		return nil, refuse("signature")
	}
	ad, err := parseAuthData(authBytes)
	if err != nil {
		return nil, err
	}
	if err := checkAuthData(ad, e); err != nil {
		return nil, err
	}
	alg, key, err := ParsePublicKey(publicKey)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(clientData)
	signed := append(append([]byte(nil), authBytes...), hash[:]...)
	if err := verifySignature(alg, key, signed, sig); err != nil {
		return nil, err
	}
	// An authenticator that keeps no counter (most synced passkeys) always
	// sends 0; one that does must move it forward.
	if ad.signCount != 0 && ad.signCount <= storedCount {
		return nil, ErrSignCount
	}
	return &Assertion{SignCount: ad.signCount, UserVerified: ad.flags&flagUV != 0, BackedUp: ad.flags&flagBS != 0}, nil
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

func checkClientData(raw []byte, wantType string, e Expect) error {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return refuse("client data is not JSON")
	}
	if cd.Type != wantType {
		return refuse("client data type %q", cd.Type)
	}
	got, err := DecodeB64(cd.Challenge)
	if err != nil || len(e.Challenge) == 0 || !bytes.Equal(got, e.Challenge) {
		return refuse("challenge")
	}
	if cd.Origin == "" || cd.Origin != e.Site.Origin {
		return refuse("origin %q", cd.Origin)
	}
	if cd.CrossOrigin {
		return refuse("made in a cross-origin frame")
	}
	if rp, ok := RelyingParty(cd.Origin); !ok || rp != e.Site.RPID {
		return refuse("origin %q is not on %q", cd.Origin, e.Site.RPID)
	}
	return nil
}

type authData struct {
	rpIDHash     []byte
	flags        byte
	signCount    uint32
	aaguid       []byte
	credentialID []byte
	publicKey    []byte
}

func parseAuthData(b []byte) (*authData, error) {
	if len(b) < 37 {
		return nil, refuse("authenticator data too short")
	}
	ad := &authData{rpIDHash: b[:32], flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	rest := b[37:]
	if ad.flags&flagAT != 0 {
		if len(rest) < 18 {
			return nil, refuse("attested credential data too short")
		}
		ad.aaguid = append([]byte(nil), rest[:16]...)
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n == 0 || n > 1023 || len(rest) < n {
			return nil, refuse("credential id length")
		}
		ad.credentialID = append([]byte(nil), rest[:n]...)
		rest = rest[n:]
		if _, used, err := decodeCBOR(rest); err != nil {
			return nil, refuse("credential public key: %v", err)
		} else {
			ad.publicKey = append([]byte(nil), rest[:used]...)
			rest = rest[used:]
		}
	}
	if ad.flags&flagED != 0 {
		_, used, err := decodeCBOR(rest)
		if err != nil {
			return nil, refuse("extensions: %v", err)
		}
		rest = rest[used:]
	}
	if len(rest) != 0 {
		return nil, refuse("%d bytes after the authenticator data", len(rest))
	}
	return ad, nil
}

func checkAuthData(ad *authData, e Expect) error {
	want := sha256.Sum256([]byte(e.Site.RPID))
	if !bytes.Equal(ad.rpIDHash, want[:]) {
		return refuse("made for another relying party")
	}
	if ad.flags&flagUP == 0 {
		return refuse("the user was not present")
	}
	if e.RequireUV && ad.flags&flagUV == 0 {
		return refuse("the user was not verified")
	}
	if ad.flags&flagBS != 0 && ad.flags&flagBE == 0 {
		return refuse("backed up but not backup eligible")
	}
	return nil
}

// COSE key parameters.
const (
	coseKty = int64(1)
	coseAlg = int64(3)
	coseCrv = int64(-1) // also RSA n
	coseX   = int64(-2) // also RSA e
	coseY   = int64(-3)

	ktyOKP = int64(1)
	ktyEC2 = int64(2)
	ktyRSA = int64(3)

	crvP256    = int64(1)
	crvEd25519 = int64(6)
)

// ParsePublicKey reads a COSE_Key and returns its algorithm and key.
func ParsePublicKey(cose []byte) (int64, crypto.PublicKey, error) {
	v, n, err := decodeCBOR(cose)
	if err != nil || n != len(cose) {
		return 0, nil, refuse("public key is not one CBOR map")
	}
	m, ok := v.(map[any]any)
	if !ok {
		return 0, nil, refuse("public key is not a map")
	}
	kty, _ := m[coseKty].(int64)
	alg, _ := m[coseAlg].(int64)
	switch {
	case kty == ktyEC2 && alg == AlgES256:
		crv, _ := m[coseCrv].(int64)
		x, _ := m[coseX].([]byte)
		y, _ := m[coseY].([]byte)
		if crv != crvP256 || len(x) != 32 || len(y) != 32 {
			return 0, nil, refuse("EC2 key is not P-256")
		}
		point := append(append([]byte{4}, x...), y...)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
		if err != nil {
			return 0, nil, refuse("EC2 key: %v", err)
		}
		return alg, pub, nil
	case kty == ktyOKP && alg == AlgEdDSA:
		crv, _ := m[coseCrv].(int64)
		x, _ := m[coseX].([]byte)
		if crv != crvEd25519 || len(x) != ed25519.PublicKeySize {
			return 0, nil, refuse("OKP key is not Ed25519")
		}
		return alg, ed25519.PublicKey(append([]byte(nil), x...)), nil
	case kty == ktyRSA && alg == AlgRS256:
		nb, _ := m[coseCrv].([]byte)
		eb, _ := m[coseX].([]byte)
		if len(nb) < 256 || len(nb) > 1024 || len(eb) == 0 || len(eb) > 4 {
			return 0, nil, refuse("RSA key size")
		}
		e := new(big.Int).SetBytes(eb)
		if !e.IsInt64() || e.Int64() < 3 || e.Int64()%2 == 0 {
			return 0, nil, refuse("RSA exponent")
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(e.Int64())}
		if pub.N.BitLen() < 2048 {
			return 0, nil, refuse("RSA key under 2048 bits")
		}
		return alg, pub, nil
	}
	return 0, nil, refuse("key type %d with algorithm %d", kty, alg)
}

func verifySignature(alg int64, key crypto.PublicKey, signed, sig []byte) error {
	switch alg {
	case AlgES256:
		pub, ok := key.(*ecdsa.PublicKey)
		sum := sha256.Sum256(signed)
		if !ok || !ecdsa.VerifyASN1(pub, sum[:], sig) {
			return refuse("bad signature")
		}
	case AlgEdDSA:
		pub, ok := key.(ed25519.PublicKey)
		if !ok || !ed25519.Verify(pub, signed, sig) {
			return refuse("bad signature")
		}
	case AlgRS256:
		pub, ok := key.(*rsa.PublicKey)
		sum := sha256.Sum256(signed)
		if !ok || rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
			return refuse("bad signature")
		}
	default:
		return refuse("algorithm %d", alg)
	}
	return nil
}
