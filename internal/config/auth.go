package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// Sign-in policies ([auth] require).
const (
	// RequireAny accepts a password, a passkey or single sign-on.
	RequireAny = "any"
	// RequireStrong refuses a password alone: a passkey, single sign-on, or
	// a password followed by a passkey. A password an admin or `platform
	// user` set is enough on its own for a day (the recovery window).
	RequireStrong = "strong"
)

// How single sign-on finds an account for an identity it has not seen.
const (
	// OIDCAccountsLink signs in only accounts that exist: linked from
	// Settings › Your account, or matched by a verified email.
	OIDCAccountsLink = "link"
	// OIDCAccountsCreate also makes a new account on first sign-in.
	OIDCAccountsCreate = "create"
)

// AuthConfig is [auth]: how people sign in once user accounts exist.
// Passwords always work as the way back in; see RequireStrong.
type AuthConfig struct {
	// Require is "any" (default) or "strong".
	Require string     `toml:"require"`
	OIDC    OIDCConfig `toml:"oidc"`
}

// OIDCConfig is [auth.oidc], single sign-on through an OpenID Connect
// provider. The client secret is not here: Settings › Users stores it
// sealed with the secrets key, like a connection value.
type OIDCConfig struct {
	// Issuer is the provider's issuer URL; "" turns single sign-on off.
	Issuer   string `toml:"issuer" json:"issuer"`
	ClientID string `toml:"client_id" json:"client_id"`
	// Label names the provider on the sign-in button; "" is the issuer's
	// host.
	Label string `toml:"label" json:"label"`
	// Scopes are asked for; openid is always among them.
	Scopes []string `toml:"scopes" json:"scopes"`
	// AllowedDomains restricts sign-in to verified emails of these
	// domains (or Google's hd claim); empty allows any.
	AllowedDomains []string `toml:"allowed_domains" json:"allowed_domains"`
	// AllowedGroups restricts sign-in to members of one of these groups,
	// read from GroupsClaim in the ID token; empty allows any.
	AllowedGroups []string `toml:"allowed_groups" json:"allowed_groups"`
	GroupsClaim   string   `toml:"groups_claim" json:"groups_claim"`
	// Accounts is "link" (default) or "create".
	Accounts string `toml:"accounts" json:"accounts"`
	// DefaultRole is the role of an account single sign-on creates:
	// "viewer" (default) or "operator". An admin is always made by hand.
	DefaultRole string `toml:"default_role" json:"default_role"`

	// ClientSecret is refused: config.toml would hold it where every agent
	// can read it.
	ClientSecret string `toml:"client_secret" json:"-"`
}

// Enabled reports whether single sign-on is configured.
func (c OIDCConfig) Enabled() bool { return c.Issuer != "" }

// ButtonLabel is what the sign-in button names: Label, else the issuer's
// host.
func (c OIDCConfig) ButtonLabel() string {
	if c.Label != "" {
		return c.Label
	}
	if u, err := url.Parse(c.Issuer); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "single sign-on"
}

// Clone copies the lists.
func (c OIDCConfig) Clone() OIDCConfig {
	out := c
	out.Scopes = cloneStrings(c.Scopes)
	out.AllowedDomains = cloneStrings(c.AllowedDomains)
	out.AllowedGroups = cloneStrings(c.AllowedGroups)
	return out
}

// Equal compares two normalized configurations.
func (c OIDCConfig) Equal(o OIDCConfig) bool {
	return c.Issuer == o.Issuer && c.ClientID == o.ClientID && c.Label == o.Label &&
		slices.Equal(c.Scopes, o.Scopes) && slices.Equal(c.AllowedDomains, o.AllowedDomains) &&
		slices.Equal(c.AllowedGroups, o.AllowedGroups) && c.GroupsClaim == o.GroupsClaim &&
		c.Accounts == o.Accounts && c.DefaultRole == o.DefaultRole
}

const (
	maxOIDCLabel   = 40
	maxOIDCEntries = 50
	maxOIDCEntry   = 200
)

// DefaultOIDCScopes are asked for when [auth.oidc] scopes is empty.
func DefaultOIDCScopes() []string { return []string{"openid", "email", "profile"} }

// NormalizeOIDC fills defaults and validates [auth.oidc]. An empty issuer
// is single sign-on off; the other fields keep their values.
func NormalizeOIDC(c OIDCConfig) (OIDCConfig, error) {
	if c.ClientSecret != "" {
		return c, errors.New("auth.oidc: client_secret does not belong in config.toml, where agents can read it; " +
			"set it under Settings › Users, which stores it sealed")
	}
	c.Issuer = strings.TrimSpace(c.Issuer)
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.Label = strings.TrimSpace(c.Label)
	c.GroupsClaim = strings.TrimSpace(c.GroupsClaim)
	if c.GroupsClaim == "" {
		c.GroupsClaim = "groups"
	}
	c.Accounts = strings.ToLower(strings.TrimSpace(c.Accounts))
	if c.Accounts == "" {
		c.Accounts = OIDCAccountsLink
	}
	if c.Accounts != OIDCAccountsLink && c.Accounts != OIDCAccountsCreate {
		return c, fmt.Errorf("auth.oidc: accounts must be %q or %q", OIDCAccountsLink, OIDCAccountsCreate)
	}
	c.DefaultRole = strings.ToLower(strings.TrimSpace(c.DefaultRole))
	if c.DefaultRole == "" {
		c.DefaultRole = "viewer"
	}
	if c.DefaultRole != "viewer" && c.DefaultRole != "operator" {
		return c, errors.New("auth.oidc: default_role must be viewer or operator; make admins by hand")
	}
	if utf8.RuneCountInString(c.Label) > maxOIDCLabel {
		return c, fmt.Errorf("auth.oidc: label is at most %d characters", maxOIDCLabel)
	}
	var err error
	if c.Scopes, err = cleanList("scopes", c.Scopes, false); err != nil {
		return c, err
	}
	if len(c.Scopes) == 0 {
		c.Scopes = DefaultOIDCScopes()
	} else if !slices.Contains(c.Scopes, "openid") {
		c.Scopes = append([]string{"openid"}, c.Scopes...)
	}
	if c.AllowedDomains, err = cleanList("allowed_domains", c.AllowedDomains, true); err != nil {
		return c, err
	}
	for i, d := range c.AllowedDomains {
		d = strings.TrimPrefix(d, "@")
		if strings.ContainsAny(d, "@/: ") || !strings.Contains(d, ".") {
			return c, fmt.Errorf("auth.oidc: allowed_domains: %q is not a domain", d)
		}
		c.AllowedDomains[i] = d
	}
	if c.AllowedGroups, err = cleanList("allowed_groups", c.AllowedGroups, false); err != nil {
		return c, err
	}
	if c.Issuer == "" {
		return c, nil
	}
	if err := checkIssuerURL(c.Issuer); err != nil {
		return c, fmt.Errorf("auth.oidc: issuer: %v", err)
	}
	if c.ClientID == "" {
		return c, errors.New("auth.oidc: client_id is required with an issuer")
	}
	if len(c.ClientID) > maxOIDCEntry {
		return c, fmt.Errorf("auth.oidc: client_id is at most %d characters", maxOIDCEntry)
	}
	return c, nil
}

// checkIssuerURL is oidc.CheckIssuer's rule, kept here so config imports no
// network code: https, or http to a loopback host.
func checkIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return errors.New("must be an https:// URL with no query or fragment")
	}
	if u.Scheme == "https" {
		return nil
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil
	}
	return errors.New("must be https:// (http:// only for a loopback host)")
}

// cleanList trims, drops empty and repeated entries, and bounds a list.
func cleanList(name string, in []string, lower bool) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if lower {
			v = strings.ToLower(v)
		}
		if v == "" || slices.Contains(out, v) {
			continue
		}
		if len(v) > maxOIDCEntry {
			return nil, fmt.Errorf("auth.oidc: %s: an entry is at most %d characters", name, maxOIDCEntry)
		}
		out = append(out, v)
	}
	if len(out) > maxOIDCEntries {
		return nil, fmt.Errorf("auth.oidc: %s: at most %d entries", name, maxOIDCEntries)
	}
	return out, nil
}

// NormalizeRequire validates an [auth] require value; "" is "any".
func NormalizeRequire(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "":
		return RequireAny, nil
	case RequireAny, RequireStrong:
		return v, nil
	}
	return v, fmt.Errorf("auth.require must be %q or %q", RequireAny, RequireStrong)
}

func finalizeAuth(a *AuthConfig) error {
	require, err := NormalizeRequire(a.Require)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	a.Require = require
	oc, err := NormalizeOIDC(a.OIDC)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	a.OIDC = oc
	return nil
}
