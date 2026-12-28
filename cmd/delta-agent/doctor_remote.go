package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The remote access check: where other devices reach Delta Agent, and whether
// that crosses the network over HTTPS. [server] public_url, tls and the
// other keys are config.toml's settings: names that stay.
var (
	msgRemoteTitle = i18n.Define("server.health.security.remote.title", "Remote access",
		"Settings › Health: the title of the check of how other devices reach Delta Agent.")
	msgRemoteLocal = i18n.Define("server.health.security.remote.local", "this machine only ({addr})",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgRemotePlainLAN = i18n.Define("server.health.security.remote.plainLAN", "other machines reach {addr} over plain HTTP",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgRemotePlainExplain = i18n.Define("server.health.security.remote.plain.explain",
		"The token and every task cross the network readable by anyone who can watch it. That may do on a network you trust; anywhere else serve HTTPS.",
		"Settings › Health: what plain HTTP beyond this machine means.")
	msgRemotePlainFix = i18n.Define("server.health.security.remote.plain.fix",
		"Set [server] public_url and tls (acme or files), or put a reverse proxy or tunnel in front: see docs/guides/remote.md",
		"Settings › Health: a fix. [server] public_url and tls are settings, acme and files their values: keep them.")
	msgRemotePlainURL = i18n.Define("server.health.security.remote.plainURL", "[server] public_url is plain HTTP ({url})",
		"Settings › Health: a check's finding. [server] public_url is a setting: keep it. {url} is an address.")
	msgRemoteProxy = i18n.Define("server.health.security.remote.proxy", "reached at {url} through a proxy that serves HTTPS",
		"Settings › Health: a check's finding. {url} is an address.")
	msgRemoteProxyExplain = i18n.Define("server.health.security.remote.proxy.explain",
		"Delta Agent listens on {addr} and expects the proxy or tunnel in front to send X-Forwarded-Proto: https.",
		"Settings › Health: what a public address behind a proxy means. {addr} is a network address; X-Forwarded-Proto is an HTTP header.")
	msgRemoteACMEPending = i18n.Define("server.health.security.remote.acmePending", "no certificate for {host} yet: the first HTTPS visit gets one",
		"Settings › Health: a check's finding. {host} is a host name.")
	msgRemoteACMEPendingExplain = i18n.Define("server.health.security.remote.acmePending.explain",
		"The certificate authority must reach {host} on port 443 (or on port 80 when [server] http_addr is set) to issue it.",
		"Settings › Health: what a missing ACME certificate means. [server] http_addr is a setting: keep it.")
	msgRemoteACMEPendingFix = i18n.Define("server.health.security.remote.acmePending.fix",
		"Open {url} once; if it fails, the server log says why",
		"Settings › Health: a fix. {url} is an address.")
	msgRemoteHTTPS = i18n.Define("server.health.security.remote.https", "HTTPS at {url}, certificate valid until {date}",
		"Settings › Health: a check's finding. {url} is an address, {date} a date.")
	msgRemoteCertExpiring = i18n.Define("server.health.security.remote.certExpiring", "the certificate for {host} expires {date}",
		"Settings › Health: a check's finding. {host} is a host name, {date} a date.")
	msgRemoteCertExpiringExplain = i18n.Define("server.health.security.remote.certExpiring.explain",
		"Browsers refuse an expired certificate, so phones and other devices lose access.",
		"Settings › Health: what an expiring certificate means.")
	msgRemoteACMERenewFix = i18n.Define("server.health.security.remote.acmeRenew.fix",
		"Delta Agent renews it while it runs, a third of its lifetime ahead; check the server log for ACME errors",
		"Settings › Health: a fix. ACME is a protocol name.")
	msgRemoteFilesRenewFix = i18n.Define("server.health.security.remote.filesRenew.fix",
		"Renew the files [server] tls_cert and tls_key name; Delta Agent reads them again",
		"Settings › Health: a fix. [server] tls_cert and tls_key are settings: keep them.")
	msgRemoteCertUnread = i18n.Define("server.health.security.remote.certUnread", "the certificate file cannot be read",
		"Settings › Health: a check's finding.")
	msgRemoteCertUnreadFix = i18n.Define("server.health.security.remote.certUnread.fix",
		"Point [server] tls_cert at a PEM certificate the server can read",
		"Settings › Health: a fix. [server] tls_cert is a setting; PEM a file format: keep them.")
	msgRemoteCertHost = i18n.Define("server.health.security.remote.certHost", "the certificate does not name {host}",
		"Settings › Health: a check's finding. {host} is a host name.")
	msgRemoteCertHostExplain = i18n.Define("server.health.security.remote.certHost.explain",
		"Browsers refuse a certificate for another name than the one in [server] public_url.",
		"Settings › Health: what a certificate for another host means. [server] public_url is a setting: keep it.")
	msgRemoteCertHostFix = i18n.Define("server.health.security.remote.certHost.fix",
		"Use a certificate for {host}, or set [server] public_url to a name the certificate holds",
		"Settings › Health: a fix. {host} is a host name; [server] public_url is a setting: keep it.")
)

// The Tailscale operator check. tailscale serve without root suggests
// `tailscale set --operator=$USER`; when that account is the one agents run
// as, every agent may change any Tailscale setting.
var (
	msgTailscaleOperatorTitle = i18n.Define("server.health.security.tailscaleOperator.title", "Tailscale operator",
		"Settings › Health: the title of the check of which account may change Tailscale's settings without sudo. Tailscale is a product name.")
	msgTailscaleOperatorPlatform = i18n.Define("server.health.security.tailscaleOperator.platform",
		"Delta Agent's user {user} is Tailscale's operator",
		"Settings › Health: a check's finding. {user} is an account name on this machine.")
	msgTailscaleOperatorAgent = i18n.Define("server.health.security.tailscaleOperator.agent",
		"the agent user {user} is Tailscale's operator",
		"Settings › Health: a check's finding, in lower case like the other findings. {user} is an account name on this machine.")
	msgTailscaleOperatorExplain = i18n.Define("server.health.security.tailscaleOperator.explain",
		"Tailscale's operator changes any Tailscale setting without sudo: anything that runs as {user} could run tailscale funnel and put Delta Agent or any other port on the public internet, or take this machine off the tailnet.",
		"Settings › Health: what it means that this account is Tailscale's operator. {user} is an account name; tailscale funnel is a command and tailnet Tailscale's word for a private network: keep them.")
	msgTailscaleOperatorAgentsExplain = i18n.Define("server.health.security.tailscaleOperator.agentsExplain",
		"Tailscale's operator changes any Tailscale setting without sudo, and agents run as {user}: any of them could run tailscale funnel and put Delta Agent or any other port on the public internet, or take this machine off the tailnet.",
		"Settings › Health: what it means that the account agents run as is Tailscale's operator. {user} is an account name; tailscale funnel is a command and tailnet Tailscale's word for a private network: keep them.")
	msgTailscaleOperatorFix = i18n.Define("server.health.security.tailscaleOperator.fix",
		"Clear the operator, and from now on run tailscale serve with sudo",
		"Settings › Health: a fix. tailscale serve and sudo are commands: keep them.")
)

// tailscalePrefsTimeout bounds tailscale debug prefs, a read of tailscaled's
// local API that answers at once or not at all.
const tailscalePrefsTimeout = 5 * time.Second

// tailscaleOperatorCheck warns when Tailscale's operator is Delta Agent's own
// account or [agent_user]'s: tailscaled takes any change from it without
// root, tailscale funnel included. It reports nothing when no tailscale CLI
// is on PATH, tailscaled does not answer, or the operator is someone else.
func tailscaleOperatorCheck(ctx context.Context, cfg config.Config) (health.Check, bool) {
	op := tailscaleOperator(ctx)
	if op == "" {
		return health.Check{}, false
	}
	var summary, explain i18n.Message
	switch {
	case isOwnAccount(op):
		// Agents run as Delta Agent's user unless [agent_user] or containers
		// keep them off it.
		summary, explain = msgTailscaleOperatorPlatform, msgTailscaleOperatorAgentsExplain
		if cfg.AgentUser.Enabled() || cfg.Container.Enabled {
			explain = msgTailscaleOperatorExplain
		}
	case cfg.AgentUser.Enabled() && sameAccount(op, strings.TrimSpace(cfg.AgentUser.Name)):
		summary, explain = msgTailscaleOperatorAgent, msgTailscaleOperatorAgentsExplain
	default:
		return health.Check{}, false
	}
	args := i18n.Args{"user": op}
	c := health.Check{ID: "security.tailscale_operator", Group: health.GroupSecurity, Status: health.Warn}
	c.Title, c.TitleMsg = msgTailscaleOperatorTitle.Say(nil)
	c.Summary, c.SummaryMsg = summary.Say(args)
	c.Explain, c.ExplainMsg = explain.Say(args)
	c.Fix = health.NewFix(msgTailscaleOperatorFix, nil).WithCommand("sudo tailscale set --operator=")
	return c, true
}

// tailscaleOperator is the OperatorUser that tailscale debug prefs prints, a
// read any local account may make. It is empty when there is no tailscale
// CLI, tailscaled does not answer, or no operator is set.
func tailscaleOperator(ctx context.Context) string {
	path, err := exec.LookPath("tailscale")
	if err != nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, tailscalePrefsTimeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, path, "debug", "prefs").Output()
	if err != nil {
		return ""
	}
	// The prefs are one JSON object; a CLI warning, if any, goes before it.
	if i := bytes.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	var prefs struct{ OperatorUser string }
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&prefs); err != nil {
		return ""
	}
	return strings.TrimSpace(prefs.OperatorUser)
}

// isOwnAccount reports whether name is the account this process runs as.
func isOwnAccount(name string) bool {
	if u, err := user.Current(); err == nil && u.Username == name {
		return true
	}
	u, err := user.Lookup(name)
	return err == nil && u.Uid == strconv.Itoa(os.Getuid())
}

// sameAccount reports whether two account names are one account: the same
// name, or two names for one uid.
func sameAccount(a, b string) bool {
	if a == b {
		return true
	}
	ua, err := user.Lookup(a)
	if err != nil {
		return false
	}
	ub, err := user.Lookup(b)
	return err == nil && ua.Uid == ub.Uid
}

// certWarnWithin is how close to its expiry a certificate is worth a
// warning: half of the window autocert renews in (a third of the lifetime,
// at most 30 days), so a 90-day certificate warns with 15 days left and a
// 6-day one with one. By then renewal has been failing for a while.
func certWarnWithin(cert *x509.Certificate) time.Duration {
	return min(cert.NotAfter.Sub(cert.NotBefore)/3, 30*24*time.Hour) / 2
}

// remoteAccessCheck reports where other devices reach Delta Agent and whether
// HTTPS protects that.
func remoteAccessCheck(cfg config.Config, now time.Time) health.Check {
	c := health.Check{ID: "security.remote", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgRemoteTitle.Say(nil)
	srv := cfg.Server
	urlArgs := i18n.Args{"url": srv.PublicURL, "addr": srv.Addr, "host": srv.PublicHost()}
	switch srv.TLS {
	case config.TLSACME:
		return acmeCheck(c, srv, urlArgs, now)
	case config.TLSFiles:
		return certFileCheck(c, srv, urlArgs, now)
	}
	switch {
	case srv.PublicURL == "" && !config.ListensBeyondLoopback(srv.Addr):
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgRemoteLocal.Say(urlArgs)
	case srv.PublicURL == "":
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgRemotePlainLAN.Say(urlArgs)
		c.Explain, c.ExplainMsg = msgRemotePlainExplain.Say(nil)
		c.Fix = health.NewFix(msgRemotePlainFix, nil).WithLink("/settings#access", placeAccess)
	case strings.HasPrefix(srv.PublicURL, "http://"):
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgRemotePlainURL.Say(urlArgs)
		c.Explain, c.ExplainMsg = msgRemotePlainExplain.Say(nil)
		c.Fix = health.NewFix(msgRemotePlainFix, nil).WithLink("/settings#access", placeAccess)
	default:
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgRemoteProxy.Say(urlArgs)
		c.Explain, c.ExplainMsg = msgRemoteProxyExplain.Say(urlArgs)
	}
	return c
}

// acmeCheck reads the certificate autocert keeps for public_url's host.
func acmeCheck(c health.Check, srv config.ServerConfig, args i18n.Args, now time.Time) health.Check {
	host := srv.PublicHost()
	// autocert's cache names an ECDSA certificate after its host and an
	// RSA one after host+rsa; either serves.
	var cert *x509.Certificate
	for _, name := range []string{host, host + "+rsa"} {
		raw, err := os.ReadFile(filepath.Join(srv.ACMEDir, name))
		if err != nil {
			continue
		}
		if leaf, err := firstCertificate(raw); err == nil {
			cert = leaf
			break
		}
	}
	if cert == nil {
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgRemoteACMEPending.Say(args)
		c.Explain, c.ExplainMsg = msgRemoteACMEPendingExplain.Say(args)
		c.Fix = health.NewFix(msgRemoteACMEPendingFix, args)
		return c
	}
	return certStatus(c, cert, args, now, msgRemoteACMERenewFix)
}

// certFileCheck reads [server] tls_cert.
func certFileCheck(c health.Check, srv config.ServerConfig, args i18n.Args, now time.Time) health.Check {
	raw, err := os.ReadFile(srv.TLSCert)
	var cert *x509.Certificate
	if err == nil {
		cert, err = firstCertificate(raw)
	}
	if err != nil {
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgRemoteCertUnread.Say(nil)
		c.Detail = err.Error()
		c.Fix = health.NewFix(msgRemoteCertUnreadFix, nil)
		return c
	}
	if err := cert.VerifyHostname(srv.PublicHost()); err != nil {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgRemoteCertHost.Say(args)
		c.Explain, c.ExplainMsg = msgRemoteCertHostExplain.Say(nil)
		c.Detail = err.Error()
		c.Fix = health.NewFix(msgRemoteCertHostFix, args)
		return c
	}
	return certStatus(c, cert, args, now, msgRemoteFilesRenewFix)
}

func certStatus(c health.Check, cert *x509.Certificate, args i18n.Args, now time.Time, renew i18n.Message) health.Check {
	dated := i18n.Args{"url": args["url"], "host": args["host"], "date": cert.NotAfter.UTC().Format("2006-01-02")}
	if cert.NotAfter.Sub(now) < certWarnWithin(cert) {
		c.Status = health.Warn
		if !now.Before(cert.NotAfter) {
			c.Status = health.Fail
		}
		c.Summary, c.SummaryMsg = msgRemoteCertExpiring.Say(dated)
		c.Explain, c.ExplainMsg = msgRemoteCertExpiringExplain.Say(nil)
		c.Fix = health.NewFix(renew, nil)
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgRemoteHTTPS.Say(dated)
	return c
}

// firstCertificate parses the first CERTIFICATE block of a PEM file, which
// for a chain is the server's own.
func firstCertificate(raw []byte) (*x509.Certificate, error) {
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return nil, errors.New("no PEM certificate in the file")
		}
		if block.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("parse the certificate: %w", err)
			}
			return cert, nil
		}
	}
}
