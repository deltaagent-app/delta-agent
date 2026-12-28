package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
)

// runSecrets is `delta-agent secrets status|relock|scrub`. None prints a token,
// a password or a value, and those are read from stdin, never from argv.
func runSecrets(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: delta-agent secrets status|relock|scrub [--config PATH]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("secrets "+args[0], flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	dryRun := fs.Bool("dry-run", false, "with scrub, count what would be masked without writing")
	tokenStdin := fs.Bool("token-stdin", false, "with scrub, read the operator token from stdin to open a locked secrets key")
	user := fs.String("user", "", "with scrub or relock, open a locked secrets key with this admin's password, read from stdin")
	_ = fs.Parse(args[1:])
	if args[0] != "scrub" && (*dryRun || *tokenStdin) {
		fmt.Fprintln(os.Stderr, "secrets: --dry-run and --token-stdin only apply to scrub")
		os.Exit(2)
	}
	if *user != "" && args[0] != "scrub" && args[0] != "relock" {
		fmt.Fprintln(os.Stderr, "secrets: --user only applies to scrub and relock")
		os.Exit(2)
	}
	if *user != "" && *tokenStdin {
		fmt.Fprintln(os.Stderr, "secrets: give either --token-stdin or --user, not both")
		os.Exit(2)
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "secrets: %v\n", err)
		os.Exit(1)
	}
	switch args[0] {
	case "status":
		printSecretsKey(os.Stdout, cfg)
	case "relock":
		if err := relockSecrets(cfg, os.Stdin, os.Stdout, *user); err != nil {
			fmt.Fprintf(os.Stderr, "secrets relock: %v\n", err)
			os.Exit(1)
		}
	case "scrub":
		// Like doctor --fix-usage, the pass needs only the database and the
		// secrets key, so it runs without herdr and beside the server.
		key, err := readOfflineKey(*tokenStdin, *user)
		if err != nil {
			fmt.Fprintf(os.Stderr, "secrets scrub: %v\n", err)
			os.Exit(1)
		}
		if err := runScrub(cfg, *dryRun, key); err != nil {
			fmt.Fprintf(os.Stderr, "secrets scrub: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "secrets: unknown command %q (status, relock or scrub)\n", args[0])
		os.Exit(2)
	}
}

// accountsExist reports whether cfg's instance has user accounts, read from
// its database read-only beside a running server. A database that cannot
// be read counts as none.
func accountsExist(ctx context.Context, cfg config.Config) bool {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		return false
	}
	defer func() { _ = st.Close() }()
	n, _, err := st.CountUsers(ctx)
	return err == nil && n > 0
}

// printSecretsKey prints the key's state as the doctor does.
func printSecretsKey(w io.Writer, cfg config.Config) {
	s := orchestrator.SecretsKeyOffline(cfg, accountsExist(context.Background(), cfg))
	switch {
	case s.State == "none" && s.Protected:
		fmt.Fprintln(w, "  secrets      no key yet; it will be locked with the operator's token")
	case s.State == "locked" && s.Protected && s.PasswordsOnly:
		fmt.Fprintf(w, "  secrets      key locked with %s alone; nothing on disk opens it\n", keySignIns(s))
		fmt.Fprintf(w, "               %s\n", s.Note)
	case s.State == "locked" && s.Protected && s.Slots+s.PasskeySlots > 0:
		fmt.Fprintf(w, "  secrets      key locked with the operator's token and %s; nothing on disk opens it\n", keySignIns(s))
	case s.State == "locked" && s.Protected:
		fmt.Fprintln(w, "  secrets      key locked with the operator's token; nothing on disk opens it")
	default:
		fmt.Fprintf(w, "  secrets      key %s: %s\n", s.State, s.Note)
	}
}

// keySignIns counts the admins' passwords and passkeys that open the key:
// "2 admins' passwords and 1 passkey".
func keySignIns(s orchestrator.SecretsKeyStatus) string {
	var parts []string
	if s.Slots > 0 || s.PasskeySlots == 0 {
		parts = append(parts, countNoun(s.Slots, "admin's password", "admins' passwords"))
	}
	if s.PasskeySlots > 0 {
		parts = append(parts, countNoun(s.PasskeySlots, "passkey", "passkeys"))
	}
	return strings.Join(parts, " and ")
}

// relockSecrets rewrites the key file under a new operator token. stdin
// gives the current token on its first line (empty for a plain key) and the
// new one on its second; an empty new token stores the key plain. With
// username, the first line is that admin's password instead, which opens
// the key with their slot: the way to give a key locked with
// admins' passwords alone a token. The key itself does not change, so a
// running server keeps working and every sealed value still opens.
func relockSecrets(cfg config.Config, in io.Reader, out io.Writer, username string) error {
	path, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		return err
	}
	state, err := secretbox.Inspect(path)
	if err != nil {
		return err
	}
	if state == secretbox.KeyMissing {
		return fmt.Errorf("there is no secrets key at %s yet", path)
	}
	f, ok := in.(*os.File)
	terminal := ok && isTerminal(f)
	r := bufio.NewReader(in)
	if username != "" {
		return relockAsAdmin(cfg, path, r, out, terminal, username)
	}
	if terminal {
		fmt.Fprintln(out, "Enter the current operator token, then the new one, each on its own line.")
		fmt.Fprintln(out, "Input is shown as you type; pipe the tokens in to keep them off the screen.")
	}
	oldToken, err := readTokenLine(r)
	if err != nil {
		return fmt.Errorf("read the current token: %w", err)
	}
	newToken, err := readTokenLine(r)
	if err != nil {
		return fmt.Errorf("read the new token: %w", err)
	}
	if err := secretbox.Relock(path, oldToken, newToken); err != nil {
		if errors.Is(err, secretbox.ErrPasswordsOnly) {
			return errors.New("the secrets key is locked with admins' passwords or passkeys alone, so no token opens it.\n" +
				"Run this again with --user NAME, an admin whose password opens the key, and give that password\n" +
				"on the first line instead of the current token")
		}
		if errors.Is(err, secretbox.ErrWrongToken) || errors.Is(err, secretbox.ErrLocked) {
			return errors.New("the current token does not open the secrets key")
		}
		return err
	}
	printRelocked(out, path, newToken, false)
	return nil
}

// relockAsAdmin is relockSecrets opening the key with username's slot. The
// account is read from the database read-only, beside a running server.
func relockAsAdmin(cfg config.Config, path string, r *bufio.Reader, out io.Writer, terminal bool, username string) error {
	password, err := readAdminPassword(r, out, terminal, sttyEcho, username)
	if err != nil {
		return err
	}
	if terminal {
		fmt.Fprintln(out, "Enter the new operator token (empty stores the key plain).")
		fmt.Fprintln(out, "Input is shown as you type; pipe it in to keep it off the screen.")
	}
	newToken, err := readTokenLine(r)
	if err != nil {
		return fmt.Errorf("read the new token: %w", err)
	}
	ctx := context.Background()
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		return fmt.Errorf("open the database to find %s: %w", username, err)
	}
	defer func() { _ = st.Close() }()
	if err := orchestrator.RelockKeyAsAdmin(ctx, st, path, username, password, newToken); err != nil {
		return err
	}
	printRelocked(out, path, newToken, true)
	return nil
}

// printRelocked says what a relock left. slots says the admins' passwords
// keep opening a key locked with the new token.
func printRelocked(out io.Writer, path, newToken string, slots bool) {
	if newToken == "" {
		fmt.Fprintf(out, "secrets key stored plain at %s: anyone who can read it can open the values\n", path)
		return
	}
	fmt.Fprintf(out, "secrets key locked with the new token at %s\n", path)
	if slots {
		fmt.Fprintln(out, "Admins' passwords and passkeys keep opening it too.")
	}
	fmt.Fprintln(out, "Set [server] token_sha256 to the new token's SHA-256 and restart the server.")
}

// readOfflineKey reads what opens a locked secrets key for a command run
// without the server: the operator token (tokenStdin) or the password of
// the admin username names, from stdin.
func readOfflineKey(tokenStdin bool, username string) (orchestrator.OfflineKey, error) {
	in := bufio.NewReader(os.Stdin)
	switch {
	case username != "":
		password, err := readAdminPassword(in, os.Stderr, isTerminal(os.Stdin), sttyEcho, username)
		return orchestrator.OfflineKey{Username: username, Password: password}, err
	case tokenStdin:
		token, err := readTokenLine(in)
		if err != nil {
			return orchestrator.OfflineKey{}, fmt.Errorf("read the operator token: %w", err)
		}
		return orchestrator.OfflineKey{Token: token}, nil
	}
	return orchestrator.OfflineKey{}, nil
}

// readAdminPassword reads the password of the admin --user names: one line
// of stdin, asked for once without echo on a terminal. It is never printed.
func readAdminPassword(in *bufio.Reader, prompt io.Writer, terminal bool, echo func(on bool), username string) (string, error) {
	if terminal {
		fmt.Fprintf(prompt, "Password for %s: ", username)
		echo(false)
		defer func() {
			echo(true)
			fmt.Fprintln(prompt)
		}()
	}
	password, err := readTokenLine(in)
	if err != nil {
		return "", fmt.Errorf("read %s's password: %w", username, err)
	}
	if password == "" {
		return "", fmt.Errorf("read %s's password: the line is empty", username)
	}
	return password, nil
}

// readTokenLine reads one line, without its line ending. A last line
// without a newline counts; no line at all is an error.
func readTokenLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		if errors.Is(err, io.EOF) {
			return "", errors.New("no line on stdin")
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
