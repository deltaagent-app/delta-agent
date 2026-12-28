package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// A command of the OS user that owns the data directory signs in to the
// running server (`delta-agent token url`, `delta-agent pause`) by leaving a file
// there, named by the hash of the code or session it made. The server moves it
// into its store when that code or session is first presented. The command
// does not write the database itself: the server reports every write it did
// not make (dbwatch.go), and a newer build's store would migrate the database
// under an older server.

// mintedDir holds the files, inside the data directory.
const mintedDir = "sign-in"

// mintedSignIn is such a file. It holds nothing that signs in: the code or
// session is known to the command alone.
type mintedSignIn struct {
	Kind           string    `json:"kind"`
	OperatorSHA256 string    `json:"operator_sha256"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// MintSignInCode makes a one-time sign-in code for the server that runs with
// cfg.
func MintSignInCode(cfg config.Config) (string, error) {
	code, err := userauth.NewSignInCode()
	if err != nil {
		return "", err
	}
	return code, mintSignIn(cfg, code, store.OperatorLink, SignInLinkLifetime)
}

// MintOperatorSession makes an operator session for the server that runs with
// cfg, which lasts for lifetime, at most SignInLinkLifetime.
func MintOperatorSession(cfg config.Config, lifetime time.Duration) (string, error) {
	session, err := userauth.NewOperatorSession()
	if err != nil {
		return "", err
	}
	return session, mintSignIn(cfg, session, store.OperatorSessionCookie, min(lifetime, SignInLinkLifetime))
}

func mintSignIn(cfg config.Config, secret, kind string, lifetime time.Duration) error {
	sha := OperatorTokenSHA256(cfg.Server)
	if sha == "" {
		return errors.New("no operator token is configured")
	}
	if cfg.Storage.DataDir == "" {
		return errors.New("no data directory is configured")
	}
	dir := filepath.Join(cfg.Storage.DataDir, mintedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sign-in folder: %w", err)
	}
	sweepMinted(dir)
	raw, err := json.Marshal(mintedSignIn{Kind: kind, OperatorSHA256: sha, ExpiresAt: time.Now().UTC().Add(lifetime)})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, userauth.HashToken(secret)), raw, 0o600); err != nil {
		return fmt.Errorf("sign-in file: %w", err)
	}
	return nil
}

// sweepMinted removes files nobody used in time. Best effort: an expired one
// signs nobody in.
func sweepMinted(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > SignInLinkLifetime {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// adoptMinted moves the sign-in a command made for secret into the store. No
// file for it is no error: the caller's lookup then finds nothing.
func (o *Orchestrator) adoptMinted(ctx context.Context, secret string) error {
	dir := o.stateDir()
	if dir == "" {
		return nil
	}
	hash := userauth.HashToken(secret)
	path := filepath.Join(dir, mintedDir, hash)
	// One at a time: whoever waits finds the row the other one made, and a
	// link's file is gone before anyone can take its row.
	o.operators.adopt.Lock()
	defer o.operators.adopt.Unlock()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sign-in file: %w", err)
	}
	if err := os.Remove(path); err != nil {
		// Left behind, it would make a one-time link work again.
		return fmt.Errorf("sign-in file: %w", err)
	}
	var m mintedSignIn
	if err := json.Unmarshal(raw, &m); err != nil {
		o.log.Warn("a command's sign-in file does not read", "err", err)
		return nil
	}
	now := time.Now().UTC()
	link := m.Kind == store.OperatorLink && userauth.IsSignInCode(secret)
	session := m.Kind == store.OperatorSessionCookie && userauth.IsOperatorSession(secret)
	if !link && !session || m.OperatorSHA256 == "" || !m.ExpiresAt.After(now) || m.ExpiresAt.After(now.Add(SignInLinkLifetime)) {
		return nil
	}
	return o.st.CreateOperatorSession(ctx, store.OperatorSessionRecord{
		TokenHash: hash, Kind: m.Kind, OperatorSHA256: m.OperatorSHA256, UserAgent: "delta-agent command", ExpiresAt: m.ExpiresAt,
	})
}
