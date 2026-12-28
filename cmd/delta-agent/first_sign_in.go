package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// prepareSignIn gives a starting server its operator token. needsToken says
// the configuration wants one and has none; with user accounts and no
// listener beyond this machine the accounts are the sign-in, and none is
// made. It returns cfg with the token's hash and the code of the one-time
// link to print, "" when nobody needs one.
func prepareSignIn(ctx context.Context, st *store.Store, cfgPath string, cfg config.Config, needsToken bool) (config.Config, string, error) {
	if needsToken && cfg.Server.CheckExposure() == nil {
		accounts, _, err := st.CountUsers(ctx)
		if err != nil {
			return cfg, "", err
		}
		needsToken = accounts == 0
	}
	return orchestrator.FirstSignIn(ctx, st, cfgPath, cfg, needsToken)
}

// signInOpen reports whether the API takes every request: no operator token
// and no user account. A store error counts as open, which only warns.
func signInOpen(ctx context.Context, st *store.Store, cfg config.Config) bool {
	if cfg.Server.AuthConfigured() {
		return false
	}
	accounts, _, err := st.CountUsers(ctx)
	return err != nil || accounts == 0
}

// announceSignIn prints the one-time link of a token this start made, to the
// terminal or the log file stderr is. The code in it is worth nothing once
// used, so the log keeps no way in; the token itself is shown by the page the
// link opens. A server that asks nobody to sign in says so instead.
func announceSignIn(out io.Writer, log *slog.Logger, format string, cfg config.Config, code string, open bool) {
	if code == "" {
		if open {
			log.Warn("sign-in is off: any program on this machine, agents included, can use Delta Agent as you; `delta-agent token new` turns it on",
				"auth", cfg.Server.Auth)
		}
		return
	}
	link := signInLink(cfg, code)
	hours := int(orchestrator.FirstSignInLifetime.Hours())
	if format == "json" {
		log.Info("open the link once to sign in; `delta-agent token url` prints another", "sign_in_url", link, "valid_hours", hours)
		return
	}
	fmt.Fprintf(out, "\nDelta Agent asks for a sign-in. Open this link to sign your browser in:\n\n  %s\n", link)
	printLinkHint(out, cfg)
	fmt.Fprintf(out, "\nIt works once, within %d hours. The page then shows your operator token to keep.\n"+
		"`delta-agent token url` prints another link.\n\n", hours)
}
