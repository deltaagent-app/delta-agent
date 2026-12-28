package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Claude Code stores an account's identity in the .claude.json in its config
// directory (or ~/.claude.json for the default account). A held sign-in names
// no account, so Delta Agent asks Anthropic which organization it belongs to
// and refuses one stored for another account. Otherwise selecting Default
// could silently spend Work's plan, and Work's limit or sign-in.

const (
	// claudeOwnerProbeTimeout bounds the identity check, on storing a sign-in
	// and on the first run after a restart.
	claudeOwnerProbeTimeout = 8 * time.Second
	// claudeOwnerProbeBodyMax is all of Anthropic's rejection body that is
	// read and thrown away.
	claudeOwnerProbeBodyMax = 64 << 10
)

// claudeOwnerProbeURL can be replaced in tests.
var claudeOwnerProbeURL = "https://api.anthropic.com/v1/messages"

// claudeTokenOwner is the account identity Anthropic reports for a credential.
type claudeTokenOwner struct {
	OrgUUID     string
	AccountUUID string
	Email       string
}

func (o claudeTokenOwner) known() bool {
	return o.OrgUUID != "" || o.AccountUUID != "" || o.Email != ""
}

// claudeIdentity is the account identity recorded in a Claude config directory.
type claudeIdentity struct {
	AccountUUID string
	OrgUUID     string
	Email       string
}

func (id claudeIdentity) known() bool {
	return id.AccountUUID != "" || id.OrgUUID != "" || id.Email != ""
}

func (id *claudeIdentity) fill(other claudeIdentity) {
	if id.AccountUUID == "" {
		id.AccountUUID = other.AccountUUID
	}
	if id.OrgUUID == "" {
		id.OrgUUID = other.OrgUUID
	}
	if id.Email == "" {
		id.Email = other.Email
	}
}

// conflicts reports whether owner names another account than id. A field
// missing on either side does not conflict.
func (id claudeIdentity) conflicts(owner claudeTokenOwner) bool {
	return differs(id.OrgUUID, owner.OrgUUID) || differs(id.AccountUUID, owner.AccountUUID) ||
		differs(id.Email, owner.Email)
}

func differs(a, b string) bool {
	return a != "" && b != "" && !strings.EqualFold(a, b)
}

// claudeAccountIdentity reads the identity in dir's .claude.json and falls
// back to dir's .credentials.json. The default account keeps .claude.json in
// the home directory, next to ~/.claude rather than inside it.
func claudeAccountIdentity(dir string) claudeIdentity {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return claudeIdentity{}
	}
	dir = filepath.Clean(dir)
	paths := []string{filepath.Join(dir, claudeGlobalConfigName)}
	if def := defaultClaudeConfigDir(); def != "" && dir == filepath.Clean(def) {
		paths = append([]string{filepath.Join(filepath.Dir(def), claudeGlobalConfigName)}, paths...)
	}
	var id claudeIdentity
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var cfg struct {
			OAuthAccount struct {
				AccountUUID      string `json:"accountUuid"`
				OrganizationUUID string `json:"organizationUuid"`
				EmailAddress     string `json:"emailAddress"`
			} `json:"oauthAccount"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		id.fill(claudeIdentity{
			AccountUUID: strings.TrimSpace(cfg.OAuthAccount.AccountUUID),
			OrgUUID:     strings.TrimSpace(cfg.OAuthAccount.OrganizationUUID),
			Email:       strings.TrimSpace(cfg.OAuthAccount.EmailAddress),
		})
	}
	if raw, err := os.ReadFile(filepath.Join(dir, claudeCredentialsName)); err == nil {
		var creds struct {
			OAuth struct {
				AccountUUID      string `json:"accountUuid"`
				OrganizationUUID string `json:"organizationUuid"`
			} `json:"claudeAiOauth"`
		}
		if json.Unmarshal(raw, &creds) == nil {
			id.fill(claudeIdentity{
				AccountUUID: strings.TrimSpace(creds.OAuth.AccountUUID),
				OrgUUID:     strings.TrimSpace(creds.OAuth.OrganizationUUID),
			})
		}
	}
	return id
}

// checkClaudeLoginAccount refuses a held credential that Anthropic says
// belongs to another account than the one it is stored for. A probe that
// cannot identify the credential (offline, rejected or an unexpected answer)
// is not a mismatch: it adds no outage of its own, and the run itself fails
// if Claude rejects the credential.
func (o *Orchestrator) checkClaudeLoginAccount(ctx context.Context, account model.ClaudeAccount, method, value string) error {
	// An account without a config directory uses the default ~/.claude files
	// only through the credential stored for it, so that config says nothing
	// about which account it belongs to.
	if strings.TrimSpace(account.ConfigDir) == "" {
		return nil
	}
	// A config directory shared by several accounts cannot name which one a
	// credential belongs to; the run's held sign-in is what decides then.
	if shared, err := o.claudeConfigDirShared(ctx, account.ConfigDir); err != nil || shared {
		return nil
	}
	want := claudeAccountIdentity(account.ConfigDir)
	if !want.known() {
		return nil
	}
	owner, err := o.claudeTokenOwnerFor(ctx, method, value)
	if err != nil {
		if o.log != nil && !errors.Is(err, ErrOffline) {
			o.log.Debug("could not verify the Claude account a held sign-in belongs to",
				"account", account.ID, "err", err)
		}
		return nil
	}
	if !want.conflicts(owner) {
		return nil
	}
	return o.claudeLoginAccountMismatch(ctx, account, owner, method)
}

// ClaudeUsageSignInCheck answers, for the usage reader
// (limits.Options.SameAccountSignIn), whether dir is signed in to the Claude
// account that owns the OAuth token Delta Agent holds for account: nil when
// it is, otherwise why not. Anthropic refuses plan usage to a token from
// `claude setup-token` (user:inference only), so the reader falls back to
// dir's own sign-in, which has user:profile. Only a positive match counts:
// the organization Anthropic names for the token must be the one dir's
// .claude.json records. A token that is not an OAuth token, cannot be opened
// or identified, or a directory without a recorded organization does not
// match, so a row never shows another account's plan. The probe is cached by
// the token's hash, as for runs. The answer never carries the credential.
func (o *Orchestrator) ClaudeUsageSignInCheck(ctx context.Context, account, dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("the account has no config directory")
	}
	want := claudeAccountIdentity(dir)
	if want.OrgUUID == "" {
		return fmt.Errorf("%s records no Claude organization", dir)
	}
	id := firstNonEmpty(strings.TrimSpace(account), DefaultClaudeAccountID)
	r, err := o.st.GetAgentLogin(ctx, transcript.AgentClaude, id)
	if err != nil {
		return errors.New("Delta Agent holds no token for this account")
	}
	if r.Method != model.LoginOAuthToken {
		return errors.New("Delta Agent holds no token for this account")
	}
	box, err := o.sealer()
	if err != nil {
		return errors.New("the token Delta Agent holds cannot be opened")
	}
	value, err := box.Open(r.Sealed)
	if err != nil {
		return errors.New("the token Delta Agent holds cannot be opened")
	}
	owner, err := o.claudeTokenOwnerFor(ctx, r.Method, value)
	if err != nil || owner.OrgUUID == "" {
		return errors.New("Anthropic did not say which account the token Delta Agent holds belongs to; Delta Agent tries again at the next read")
	}
	if strings.EqualFold(owner.OrgUUID, want.OrgUUID) && !want.conflicts(owner) {
		return nil
	}
	acct, err := o.claudeAccount(ctx, id)
	if err != nil {
		return fmt.Errorf("the token Delta Agent holds belongs to another Claude organization than the one signed in at %s", dir)
	}
	return o.claudeLoginAccountMismatch(ctx, acct, owner, r.Method)
}

// claudeConfigDirShared reports whether more than one configured Claude
// account uses dir. A listing failure is fail-open like an unidentifiable
// credential.
func (o *Orchestrator) claudeConfigDirShared(ctx context.Context, dir string) (bool, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false, nil
	}
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return false, err
	}
	dir = filepath.Clean(dir)
	count := 0
	for _, account := range accounts {
		if strings.TrimSpace(account.ConfigDir) == "" {
			continue
		}
		if filepath.Clean(account.ConfigDir) == dir {
			count++
			if count > 1 {
				return true, nil
			}
		}
	}
	return false, nil
}

// claudeLoginAccountMismatch names the account a credential belongs to, when
// it is configured here, and how to store the right one.
func (o *Orchestrator) claudeLoginAccountMismatch(ctx context.Context, account model.ClaudeAccount, owner claudeTokenOwner, method string) error {
	actual := ""
	if accounts, err := o.ClaudeAccountConfigs(ctx); err == nil {
		for _, a := range accounts {
			if a.ID == account.ID || strings.TrimSpace(a.ConfigDir) == "" {
				continue
			}
			id := claudeAccountIdentity(a.ConfigDir)
			if (owner.OrgUUID != "" && strings.EqualFold(owner.OrgUUID, id.OrgUUID)) ||
				(owner.AccountUUID != "" && strings.EqualFold(owner.AccountUUID, id.AccountUUID)) ||
				(owner.Email != "" && strings.EqualFold(owner.Email, id.Email)) {
				actual = a.Label
				break
			}
		}
	}
	fix := fmt.Sprintf("enter a token from `claude setup-token` for the account signed in at %s", account.ConfigDir)
	if strings.TrimSpace(account.ConfigDir) == "" {
		fix = fmt.Sprintf("enter a token from `claude setup-token` for %q", account.Label)
	}
	if method == model.LoginAPIKey {
		fix = fmt.Sprintf("enter an API key for %q", account.Label)
	}
	if actual != "" {
		return fmt.Errorf("this sign-in belongs to Claude account %q, not %q; store it under %q, or %s",
			actual, account.Label, actual, fix)
	}
	ownerName := owner.OrgUUID
	switch {
	case ownerName == "":
		ownerName = owner.AccountUUID
	case owner.AccountUUID != "" && ownerName != owner.AccountUUID:
		ownerName += " (" + owner.AccountUUID + ")"
	}
	if ownerName == "" {
		ownerName = owner.Email
	}
	return fmt.Errorf("this sign-in belongs to Claude organization %s, not %q; %s", ownerName, account.Label, fix)
}

// claudeTokenOwnerFor probes a credential once and keeps the answer by the
// credential's hash, never the credential itself. A failed probe is not
// cached, so a later check can try again.
func (o *Orchestrator) claudeTokenOwnerFor(ctx context.Context, method, value string) (claudeTokenOwner, error) {
	sum := sha256.Sum256([]byte(method + "\x00" + value))
	key := string(sum[:])
	if v, ok := o.claudeLoginOwners.Load(key); ok {
		return v.(claudeTokenOwner), nil
	}
	probe := o.claudeLoginProbe
	if probe == nil {
		probe = o.probeClaudeTokenOwner
	}
	owner, err := probe(ctx, method, value)
	if err != nil {
		return claudeTokenOwner{}, err
	}
	if !owner.known() {
		return claudeTokenOwner{}, errors.New("Anthropic did not identify the sign-in's account")
	}
	o.claudeLoginOwners.Store(key, owner)
	return owner, nil
}

// probeClaudeTokenOwner asks Anthropic which organization a credential
// belongs to. The empty Messages request is rejected before any model runs,
// but an accepted credential still gets its organization in the response
// header; that works for an API key and for a setup token's user:inference
// scope alike.
func (o *Orchestrator) probeClaudeTokenOwner(ctx context.Context, method, value string) (claudeTokenOwner, error) {
	probeCtx, cancel := context.WithTimeout(ctx, claudeOwnerProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, claudeOwnerProbeURL, strings.NewReader("{}"))
	if err != nil {
		return claudeTokenOwner{}, err
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	if method == model.LoginAPIKey {
		req.Header.Set("x-api-key", value)
	} else {
		req.Header.Set("Authorization", "Bearer "+value)
	}
	client := &http.Client{
		Timeout:   claudeOwnerProbeTimeout,
		Transport: OutboundTransport{Offline: o.Offline},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return claudeTokenOwner{}, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, claudeOwnerProbeBodyMax))
	org := strings.TrimSpace(resp.Header.Get("anthropic-organization-id"))
	if org == "" {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return claudeTokenOwner{}, fmt.Errorf("Anthropic rejected the sign-in (HTTP %d)", resp.StatusCode)
		}
		return claudeTokenOwner{}, fmt.Errorf("Anthropic did not identify the sign-in's organization (HTTP %d)", resp.StatusCode)
	}
	return claudeTokenOwner{OrgUUID: org}, nil
}
