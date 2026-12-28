package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/userauth"
)

const tokenUsage = `usage:
  delta-agent token url [--config PATH]
        print a one-time link that signs a browser in to the running server
  delta-agent token new [--config PATH] [--if-missing] [--current-token-stdin]
  delta-agent token rotate [--config PATH] [--current-token-stdin]
        replace the operator token (both do the same)
`

// runToken is `delta-agent token`: the ways into a server, local or remote, for
// whoever owns its files. It runs as the OS user that owns config.toml and
// the data directory, so that person can always sign in again.
func runToken(args []string) {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "url":
		fs := flag.NewFlagSet("token url", flag.ExitOnError)
		cfgPath := fs.String("config", "", "configuration file")
		_ = fs.Parse(args[1:])
		if err := tokenURL(*cfgPath, os.Getenv, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "token url: %v\n", err)
			os.Exit(1)
		}
	case "new", "rotate":
		fs := flag.NewFlagSet("token "+verb, flag.ExitOnError)
		cfgPath := fs.String("config", "", "configuration file")
		ifMissing := false
		if verb == "new" {
			fs.BoolVar(&ifMissing, "if-missing", false, "do nothing when a token is already configured")
		}
		currentStdin := fs.Bool("current-token-stdin", false, "read the current operator token from stdin, to lock the secrets key under the new one")
		_ = fs.Parse(args[1:])
		var current io.Reader
		if *currentStdin {
			current = os.Stdin
		}
		if err := newToken(*cfgPath, ifMissing, current, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "token %s: %v\n", verb, err)
			os.Exit(1)
		}
	default:
		fmt.Fprint(os.Stderr, tokenUsage)
		os.Exit(2)
	}
}

// tokenURL prints a one-time sign-in link for the server that runs with this
// configuration. The link signs in as the operator without the
// token, which nobody needs to remember for it, and so does not open a locked
// secrets key.
func tokenURL(cfgPath string, getenv func(string) string, out io.Writer) error {
	if orchestrator.IsRunToken(strings.TrimSpace(getenv("DELTA_AGENT_TOKEN"))) {
		return errors.New("this shell belongs to a task (DELTA_AGENT_TOKEN is an agent's run token); signing in as the operator is the human's to do, from their own terminal")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if !cfg.Server.AuthConfigured() {
		if cfg.Server.NeedsToken(!fileExists(cfg.Server.DB)) {
			return errors.New("no operator token yet: start the server, which makes one and prints a sign-in link")
		}
		return errors.New("no operator token is configured, so no link is needed to sign in with one. `delta-agent token new` makes one and turns sign-in on; with user accounts alone, `delta-agent user passwd NAME` is the way back in")
	}
	code, err := orchestrator.MintSignInCode(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Sign in by opening (once, within %d minutes, while the server runs):\n  %s\n",
		int(orchestrator.SignInLinkLifetime.Minutes()), signInLink(cfg, code))
	printLinkHint(out, cfg)
	return nil
}

// signInLink is a link that signs a browser in with token, the operator's or
// a one-time code. It goes in the fragment, which no browser sends to a
// server or a proxy's log.
func signInLink(cfg config.Config, token string) string {
	return signInBase(cfg) + "/#token=" + token
}

// printLinkHint says what to do where the listener's own address is not the
// one a browser uses (a published container port, a tunnel).
func printLinkHint(out io.Writer, cfg config.Config) {
	if cfg.Server.PublicURL == "" {
		fmt.Fprintln(out, "  (or /#token=… after the address you browse to)")
	}
}

// newToken makes a random operator token, stores only its SHA-256 in
// config.toml ([server] token_sha256) with sign-in on, and prints the token once with a
// sign-in link. A secrets key locked under the current token is locked under
// the new one first, which needs the current token on current; without it
// the command refuses rather than leave every sealed value unreadable. A key
// locked with admins' passwords and passkeys alone is left as it
// is: the server wraps it under the new token once an admin's sign-in opens
// it and the token is used.
func newToken(cfgPath string, ifMissing bool, current io.Reader, out io.Writer) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if ifMissing && cfg.Server.Auth == config.AuthOff {
		fmt.Fprintln(out, "Sign-in is off ([server] auth = \"off\"); `delta-agent token new` turns it on.")
		return nil
	}
	if ifMissing && cfg.Server.AuthConfigured() {
		fmt.Fprintln(out, "An operator token is already configured; `delta-agent token new` makes another.")
		return nil
	}
	token, err := userauth.NewOperatorToken()
	if err != nil {
		return err
	}
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		return err
	}
	info, err := secretbox.Describe(keyPath)
	if err != nil {
		return err
	}
	oldToken := cfg.Server.Token
	relocked, passwordsOnly := false, false
	restore := "" // what the key goes back to if config.toml cannot be written; "" is plain
	switch {
	case info.State == secretbox.KeyLocked && !info.Token:
		// No token opens it, so there is nothing to rewrap: the new token
		// joins the admins' key slots once the server has the key open.
		passwordsOnly = true
	case info.State == secretbox.KeyPlain:
		// Lock it with the new token now. A server still running on the old
		// token locks a plain key with that one at its next sign-in, and the
		// new token would not open it after the restart.
		if err := secretbox.Relock(keyPath, "", token); err != nil {
			return err
		}
		relocked = true
	case info.State == secretbox.KeyLocked:
		if oldToken == "" {
			if current == nil {
				return errors.New("the secrets key is locked with the current operator token: pipe that token in with --current-token-stdin so the key is locked with the new one, or every sealed value becomes unreadable. If the token is lost and the server still runs, sign in with `delta-agent token url` and make the new token under Settings › Access: the server moves the key it holds open")
			}
			if oldToken, err = readTokenLine(bufio.NewReader(current)); err != nil {
				return fmt.Errorf("read the current token: %w", err)
			}
		}
		if err := secretbox.Relock(keyPath, oldToken, token); err != nil {
			if errors.Is(err, secretbox.ErrWrongToken) || errors.Is(err, secretbox.ErrLocked) {
				return errors.New("the current token does not open the secrets key; nothing changed")
			}
			return err
		}
		relocked, restore = true, oldToken
	}
	if cfg, err = orchestrator.SetOperatorToken(cfgPath, token); err != nil {
		if relocked {
			if back := secretbox.Relock(keyPath, token, restore); back != nil {
				return fmt.Errorf("%w; the secrets key is now locked with this token, which was not saved: %s", err, token)
			}
		}
		return err
	}
	fmt.Fprintln(out, "New operator token (shown once; keep it like a password):")
	fmt.Fprintf(out, "  %s\n", token)
	fmt.Fprintf(out, "Sign in by opening:\n  %s\n", signInLink(cfg, token))
	printLinkHint(out, cfg)
	if relocked {
		fmt.Fprintln(out, "The secrets key is locked with the new token.")
	}
	if passwordsOnly {
		fmt.Fprintln(out, "The secrets key is locked with admins' passwords or passkeys alone. After the restart, once an")
		fmt.Fprintln(out, "admin's sign-in has opened it, the first request with this token locks it with the token too,")
		fmt.Fprintln(out, "and from then on the token is the way back in should every admin lose theirs.")
	}
	fmt.Fprintln(out, "config.toml holds only its SHA-256 ([server] token_sha256). A running server")
	fmt.Fprintln(out, "keeps the old token until it restarts.")
	return nil
}

// signInBase is where a person opens Delta Agent: public_url, else the
// listener on this machine.
func signInBase(cfg config.Config) string {
	if cfg.Server.PublicURL != "" {
		return cfg.Server.PublicURL
	}
	return pauseServerURL("", cfg, func(string) string { return "" })
}
