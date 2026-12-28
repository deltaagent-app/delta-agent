package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/webauthn"
)

// Passkeys. A passkey signs a person in on its own, or confirms
// their password as a second factor. Once an account has one, a password
// sign-in always asks for it, except inside the password's recovery window.
//
// The relying party is the host name the browser is on, so a passkey works
// at the address it was made at only: Delta Agent reached at localhost and at
// a tailnet name holds separate passkeys. An account whose passkeys are all
// at another address cannot confirm a password here (ErrPasskeyElsewhere):
// letting the password through instead would make a second factor that any
// request naming another allowed Host skips.

const (
	// maxPasskeys bounds one account's passkeys.
	maxPasskeys = 20
	// maxPasskeyName bounds a passkey's name, in characters.
	maxPasskeyName = 80
	// rpName is how the browser names Delta Agent when it makes a passkey.
	rpName = "Platform"
)

// ErrStrongSignIn refuses a password alone where [auth] require is strong.
var ErrStrongSignIn = errors.New("a password alone does not sign in here: use a passkey or single sign-on; " +
	"after an admin resets your password, or `delta-agent user passwd`, it works alone for 24 hours")

// ErrPasskeysUnavailable refuses a passkey ceremony at an address that
// cannot hold one.
var ErrPasskeysUnavailable = errors.New("this address cannot hold passkeys: open Delta Agent at a host name over https, or at localhost (not an IP address)")

// PasskeyElsewhereError refuses a password whose account's passkeys belong
// to other addresses.
type PasskeyElsewhereError struct{ Hosts []string }

func (e *PasskeyElsewhereError) Error() string {
	return fmt.Sprintf("this account confirms its password with a passkey, and its passkeys work at %s only: sign in there",
		strings.Join(e.Hosts, ", "))
}

type passkeyFlowKind int

const (
	flowPasskeySignIn passkeyFlowKind = iota + 1
	flowSecondFactor
	flowRegister
	// flowSecretsKey opens the secrets key for someone already signed in
	// (key_passkeys.go); it signs nobody in.
	flowSecretsKey
)

type passkeyFlow struct {
	kind      passkeyFlowKind
	userID    string
	challenge []byte
	site      webauthn.Site
}

// PasskeyChallenge is a passkey sign-in or second factor to answer.
type PasskeyChallenge struct {
	Flow    string                  `json:"flow"`
	Options webauthn.RequestOptions `json:"options"`
}

// PasskeyCreation is a passkey registration to answer.
type PasskeyCreation struct {
	Flow    string                   `json:"flow"`
	Options webauthn.CreationOptions `json:"options"`
}

func siteReady(site webauthn.Site) error {
	if site.RPID == "" || site.Origin == "" {
		return ErrPasskeysUnavailable
	}
	return nil
}

// passwordSecondFactor returns the passkey challenge that confirms rec's
// password, nil when rec has no passkey.
func (o *Orchestrator) passwordSecondFactor(ctx context.Context, rec store.UserRecord, site webauthn.Site) (*PasskeyChallenge, error) {
	keys, err := o.st.ListPasskeys(ctx, rec.ID)
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	allow := make([]webauthn.CredentialDescriptor, 0, len(keys))
	hosts := make([]string, 0, len(keys))
	// Passkeys that open the secrets key are asked for what opens it.
	holders := o.slotPasskeys(rec.ID)
	var prf [][]byte
	for _, k := range keys {
		if site.RPID != "" && k.RPID == site.RPID {
			id, err := webauthn.DecodeB64(k.CredentialID)
			if err == nil {
				allow = append(allow, webauthn.Descriptor(id, k.Transports))
				if slices.Contains(holders, k.ID) {
					prf = append(prf, id)
				}
			}
		}
		if !slices.Contains(hosts, k.RPID) {
			hosts = append(hosts, k.RPID)
		}
	}
	if len(allow) == 0 {
		return nil, &PasskeyElsewhereError{Hosts: hosts}
	}
	return o.passkeyChallenge(flowSecondFactor, rec.ID, site, allow, prf)
}

// passkeyChallenge starts an assertion. A second factor needs presence only
// and asks the credentials in prf for their PRF output; every other kind
// needs user verification and asks whichever passkey answers.
func (o *Orchestrator) passkeyChallenge(kind passkeyFlowKind, userID string, site webauthn.Site, allow []webauthn.CredentialDescriptor, prf [][]byte) (*PasskeyChallenge, error) {
	challenge, err := webauthn.NewChallenge()
	if err != nil {
		return nil, err
	}
	flow, err := o.signIn.passkeys.put("", passkeyFlow{kind: kind, userID: userID, challenge: challenge, site: site}, passkeyFlowTTL)
	if err != nil {
		return nil, err
	}
	opts := webauthn.NewRequestOptions(site, challenge, allow, kind != flowSecondFactor)
	if kind == flowSecondFactor {
		opts.AskPRFOf(prf)
	} else {
		opts.AskPRF()
	}
	return &PasskeyChallenge{Flow: flow, Options: opts}, nil
}

// BeginPasskeySignIn starts a sign-in with any passkey the browser holds
// for site.
func (o *Orchestrator) BeginPasskeySignIn(ctx context.Context, site webauthn.Site) (*PasskeyChallenge, error) {
	if err := siteReady(site); err != nil {
		return nil, err
	}
	return o.passkeyChallenge(flowPasskeySignIn, "", site, nil, nil)
}

// passkeyRefusal is an assertion that failed a check. why is for the log
// only: the person is told that the passkey was not accepted.
type passkeyRefusal struct{ why string }

func (e *passkeyRefusal) Error() string { return "passkey refused: " + e.why }

// checkedAssertion is a passkey that passed every check, and whose it is.
type checkedAssertion struct {
	key  *store.PasskeyRecord
	got  *webauthn.Assertion
	user store.UserRecord
}

// checkAssertion checks a passkey's answer to flow, given at site, and
// returns whose passkey it is: an account that exists and is enabled. A
// failed check is a *passkeyRefusal.
func (o *Orchestrator) checkAssertion(ctx context.Context, flow passkeyFlow, site webauthn.Site, resp webauthn.AssertionResponse) (*checkedAssertion, error) {
	refuse := func(why string, args ...any) (*checkedAssertion, error) {
		return nil, &passkeyRefusal{why: fmt.Sprintf(why, args...)}
	}
	if site != flow.site {
		return refuse("answered at %s, asked at %s", site.Origin, flow.site.Origin)
	}
	rawID, err := resp.CredentialID()
	if err != nil {
		return refuse("%v", err)
	}
	key, err := o.st.GetPasskeyByCredential(ctx, webauthn.B64.EncodeToString(rawID))
	if errors.Is(err, store.ErrNotFound) {
		return refuse("a passkey this server does not hold")
	}
	if err != nil {
		return nil, err
	}
	if flow.userID != "" && key.UserID != flow.userID {
		return refuse("another account's passkey")
	}
	if key.RPID != flow.site.RPID {
		return refuse("a passkey of %s answered at %s", key.RPID, flow.site.RPID)
	}
	if handle, err := resp.UserHandle(); err != nil || (handle != nil && string(handle) != key.UserID) {
		return refuse("user handle")
	}
	pub, err := webauthn.DecodeB64(key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("passkey %s: stored key: %w", key.ID, err)
	}
	got, err := webauthn.VerifyAssertion(webauthn.Expect{
		Site: flow.site, Challenge: flow.challenge, RequireUV: flow.kind != flowSecondFactor,
	}, pub, key.SignCount, resp)
	if err != nil {
		return refuse("%v", err)
	}
	rec, err := o.st.GetUser(ctx, key.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return refuse("its account is gone")
	}
	if err != nil {
		return nil, err
	}
	if rec.Disabled() {
		return refuse("its account is disabled")
	}
	return &checkedAssertion{key: key, got: got, user: *rec}, nil
}

// FinishPasskeySignIn checks a passkey's answer to a sign-in or second
// factor challenge and opens a session. Every refusal is ErrUnauthorized:
// the reason goes to the log only.
func (o *Orchestrator) FinishPasskeySignIn(ctx context.Context, site webauthn.Site, flowID string, resp webauthn.AssertionResponse, userAgent string) (*SignInResult, error) {
	flow, ok := o.signIn.passkeys.take(flowID)
	if !ok || (flow.kind != flowPasskeySignIn && flow.kind != flowSecondFactor) {
		return nil, fmt.Errorf("%w: the sign-in took too long or was already used; start again", ErrUnauthorized)
	}
	a, err := o.checkAssertion(ctx, flow, site, resp)
	if refused := (*passkeyRefusal)(nil); errors.As(err, &refused) {
		o.log.Info("passkey sign-in refused", "reason", refused.why)
		return nil, fmt.Errorf("%w: the passkey was not accepted", ErrUnauthorized)
	}
	if err != nil {
		return nil, err
	}
	if err := o.st.UsePasskey(ctx, a.key.ID, a.got.SignCount, a.got.BackedUp, time.Now().UTC()); err != nil {
		return nil, err
	}
	// An admin's passkey opens a locked secrets key, or gets its slot while
	// the key is open. An output without user verification comes from
	// another secret of the authenticator, so it opens nothing.
	if a.got.UserVerified {
		o.keySlotPasskey(ctx, a.user, a.key.ID, resp.PRF())
	}
	method := model.SignInPasskey
	if flow.kind == flowSecondFactor {
		method = model.SignInPasswordPasskey
	}
	token, err := o.completeSignIn(ctx, a.user, method, userAgent, map[string]any{"passkey": a.key.ID})
	if err != nil {
		return nil, err
	}
	return &SignInResult{Token: token, User: &a.user.User}, nil
}

// BeginPasskeyRegistration starts making a passkey for userID at site.
func (o *Orchestrator) BeginPasskeyRegistration(ctx context.Context, userID string, site webauthn.Site) (*PasskeyCreation, error) {
	if err := siteReady(site); err != nil {
		return nil, err
	}
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	keys, err := o.st.ListPasskeys(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(keys) >= maxPasskeys {
		return nil, fmt.Errorf("%w: an account holds at most %d passkeys; remove one first", ErrInvalid, maxPasskeys)
	}
	exclude := make([]webauthn.CredentialDescriptor, 0, len(keys))
	for _, k := range keys {
		if k.RPID != site.RPID {
			continue
		}
		if id, err := webauthn.DecodeB64(k.CredentialID); err == nil {
			exclude = append(exclude, webauthn.Descriptor(id, k.Transports))
		}
	}
	challenge, err := webauthn.NewChallenge()
	if err != nil {
		return nil, err
	}
	flow, err := o.signIn.passkeys.put("", passkeyFlow{kind: flowRegister, userID: userID, challenge: challenge, site: site}, passkeyFlowTTL)
	if err != nil {
		return nil, err
	}
	user := webauthn.UserEntity{ID: webauthn.B64.EncodeToString([]byte(rec.ID)), Name: rec.Username, DisplayName: rec.Name()}
	return &PasskeyCreation{Flow: flow, Options: webauthn.NewCreationOptions(site, rpName, user, challenge, exclude)}, nil
}

// RegisterPasskeyInput finishes a registration.
type RegisterPasskeyInput struct {
	Flow       string                        `json:"flow"`
	Name       string                        `json:"name"`
	Credential webauthn.RegistrationResponse `json:"credential"`
}

func passkeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxPasskeyName {
		return "", fmt.Errorf("%w: name the passkey in 1 to %d characters", ErrInvalid, maxPasskeyName)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: a passkey name has no control characters", ErrInvalid)
		}
	}
	return name, nil
}

// FinishPasskeyRegistration checks the browser's new credential and adds it
// to userID's account. An admin's passkey opens the secrets key too when it
// can (key_passkeys.go).
func (o *Orchestrator) FinishPasskeyRegistration(ctx context.Context, userID string, site webauthn.Site, in RegisterPasskeyInput) (*AddedPasskey, error) {
	name, err := passkeyName(in.Name)
	if err != nil {
		return nil, err
	}
	flow, ok := o.signIn.passkeys.take(in.Flow)
	if !ok || flow.kind != flowRegister || flow.userID != userID {
		return nil, fmt.Errorf("%w: the registration took too long or was already used; start again", ErrInvalid)
	}
	if site != flow.site {
		return nil, fmt.Errorf("%w: the passkey was made at another address than it was asked for", ErrInvalid)
	}
	cred, err := webauthn.VerifyRegistration(webauthn.Expect{Site: flow.site, Challenge: flow.challenge}, in.Credential)
	if err != nil {
		o.log.Info("passkey registration refused", "user", userID, "err", err)
		return nil, fmt.Errorf("%w: the browser's passkey did not pass the checks; try again", ErrInvalid)
	}
	rec, err := o.st.CreatePasskey(ctx, store.PasskeyRecord{
		Passkey: model.Passkey{
			Name: name, RPID: flow.site.RPID, BackedUp: cred.BackedUp,
			Discoverable: cred.Discoverable != nil && *cred.Discoverable,
		},
		UserID: userID, CredentialID: webauthn.B64.EncodeToString(cred.ID),
		PublicKey: webauthn.B64.EncodeToString(cred.PublicKey), Algorithm: cred.Algorithm,
		SignCount: cred.SignCount, Transports: cred.Transports,
	})
	if errors.Is(err, store.ErrDuplicate) {
		return nil, &DuplicateNameError{Message: "this passkey is already registered"}
	}
	if err != nil {
		return nil, err
	}
	added := AddedPasskey{Passkey: rec.Passkey}
	if user, err := o.st.GetUser(ctx, userID); err == nil {
		added.OpensKey, added.ConfirmKey = o.keySlotNewPasskey(ctx, *user, rec.ID, cred.UserVerified, in.Credential.PRF())
	}
	o.timeline(ctx, "", "", "user.passkey_added", map[string]any{"user": userID, "passkey": rec.ID, "name": rec.Name, "rp_id": rec.RPID})
	o.publishUsers()
	return &added, nil
}

// ListOwnPasskeys returns the user's passkeys.
func (o *Orchestrator) ListOwnPasskeys(ctx context.Context, userID string) ([]model.Passkey, error) {
	recs, err := o.st.ListPasskeys(ctx, userID)
	if err != nil {
		return nil, err
	}
	holders := o.slotPasskeys(userID)
	out := make([]model.Passkey, len(recs))
	for i, r := range recs {
		out[i] = r.Passkey
		out[i].OpensKey = slices.Contains(holders, r.ID)
	}
	return out, nil
}

// RenameOwnPasskey renames one of the user's passkeys.
func (o *Orchestrator) RenameOwnPasskey(ctx context.Context, userID, id, name string) (*model.Passkey, error) {
	name, err := passkeyName(name)
	if err != nil {
		return nil, err
	}
	rec, err := o.st.RenamePasskey(ctx, userID, id, name)
	if err != nil {
		return nil, err
	}
	rec.OpensKey = slices.Contains(o.slotPasskeys(userID), id)
	o.publishUsers()
	return &rec.Passkey, nil
}

// DeleteOwnPasskey removes one of the user's passkeys and its key slot. The
// account keeps at least one way to sign in, and the secrets key at least
// one that opens it.
func (o *Orchestrator) DeleteOwnPasskey(ctx context.Context, userID, id string) error {
	if err := o.keepPasskeyWayIn(ctx, userID, id); err != nil {
		return err
	}
	rec, err := o.st.DeletePasskey(ctx, userID, id)
	if err != nil {
		return signInMethodError(err)
	}
	o.dropKeySlot(userID, "passkey removed", passkeySlot(userID, id))
	o.timeline(ctx, "", "", "user.passkey_removed", map[string]any{"user": userID, "passkey": rec.ID, "name": rec.Name})
	o.publishUsers()
	return nil
}

func signInMethodError(err error) error {
	if errors.Is(err, store.ErrLastSignIn) {
		return fmt.Errorf("%w: this is the last way your account signs in; add a passkey, link single sign-on or have an admin set a password first", ErrInvalid)
	}
	return err
}
