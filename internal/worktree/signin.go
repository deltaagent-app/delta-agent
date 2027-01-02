package worktree

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/gitguard"
)

// A sign-in that never answers. Git asks its credential helpers, and gh, glab
// and az their keyring, for the sign-in to a host. A locked keyring, or a
// helper that hangs, holds that question up until the call around it is ended.
// It is told apart from a sign-in that is missing or refused, which answers at
// once and needs something else from the person.

// ErrSignInNoAnswer means the sign-in to a Git host did not answer in time.
var ErrSignInNoAnswer = errors.New("worktree: the Git sign-in did not answer in time")

// errTimedOut marks a CLI call that was ended because its time was up. It is
// not context.DeadlineExceeded, which the API reads as an agent runtime that
// is gone.
var errTimedOut = errors.New("did not answer in time")

// signInWait bounds one question to a sign-in that answers by itself, without
// a person, when it works.
var signInWait = 10 * time.Second

// SetWaitsForTest shortens the bounds of a CLI call and of a question to a
// sign-in, for tests of other packages, and returns what restores them.
func SetWaitsForTest(cli, signIn time.Duration) (restore func()) {
	oldCLI, oldSignIn := cliTimeout, signInWait
	cliTimeout, signInWait = cli, signIn
	return func() { cliTimeout, signInWait = oldCLI, oldSignIn }
}

// signInNoAnswer names the host and what to try. tail, when given, says what
// was done before it.
func signInNoAnswer(host, tail string) error {
	if host == "" {
		host = "the Git host"
	}
	return fmt.Errorf("%w: %s; unlock the keyring on the machine of this task, or sign in to %s there again, then try again%s",
		ErrSignInNoAnswer, host, host, tail)
}

// SignInAnswer is how the sign-in to a host answered.
type SignInAnswer string

const (
	// SignInAnswered: a helper gave a sign-in. Whether the host accepts it is
	// not known.
	SignInAnswered SignInAnswer = "answered"
	// SignInMissing: the helpers answered that they have none.
	SignInMissing SignInAnswer = "missing"
	// SignInHung: nothing answered in time.
	SignInHung SignInAnswer = "no_answer"
	// SignInUnknown: it could not be asked, or the caller gave up first.
	SignInUnknown SignInAnswer = "unknown"
)

// SignIn is a host that Git reaches over HTTP, and so with a credential helper.
type SignIn struct {
	Host string
	// dir is where Git's configuration is read. address can hold a sign-in: it
	// is never shown, logged or put in argv.
	dir, address string
}

// signInAt is the sign-in for a remote's address; ok is false for one that
// asks no credential helper: SSH, a folder, or an address with a password.
func signInAt(dir, address string) (s SignIn, ok bool) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return s, false
	}
	if _, has := u.User.Password(); has {
		return s, false
	}
	u.RawQuery, u.Fragment = "", ""
	return SignIn{Host: strings.ToLower(u.Host), dir: dir, address: u.String()}, true
}

// Ask asks Git's credential helpers for the sign-in, as a push does, and drops
// what they answer. It returns within signInWait and asks no person: a prompt
// that Git would show counts as a missing sign-in.
func (s SignIn) Ask(ctx context.Context) SignInAnswer {
	ctx, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	cmd, err := gitguard.Command(ctx, s.dir, "credential", "fill")
	if err != nil {
		return SignInUnknown
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GCM_INTERACTIVE=never")
	cmd.Stdin = strings.NewReader("url=" + s.address + "\n\n")
	// Output stays nil: standard output is the password.
	err = childproc.Run(cmd)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return SignInAnswered
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return SignInHung
	case ctx.Err() == nil && errors.As(err, &exit):
		return SignInMissing
	}
	return SignInUnknown
}

// gitTimedOut is the error of a Git call to address that ran out of time: of
// the sign-in when that does not answer now either, else of kind.
func gitTimedOut(ctx context.Context, dir, address string, kind error, what string) error {
	host := remoteHost(address)
	// The caller's own time can be up as well; the question is short.
	if s, ok := signInAt(dir, address); ok && s.Ask(context.WithoutCancel(ctx)) == SignInHung {
		return signInNoAnswer(host, "")
	}
	if host == "" {
		host = "the remote"
	}
	return fmt.Errorf("%w: %s%s took too long to answer; check that this machine reaches it, "+
		"and that its Git sign-in answers (a locked keyring holds it up)", kind, what, host)
}

// cliFailed is the error of a CLI call: said is what it printed.
func cliFailed(kind error, call, said string, err error) error {
	if errors.Is(err, errTimedOut) {
		return fmt.Errorf("%w: %s %w", kind, call, errTimedOut)
	}
	return fmt.Errorf("%w: %s: %s", kind, call, said)
}

// cliSignInHung reports whether a CLI call that ended with err ran out of time
// because the CLI's sign-in to host does not answer.
func cliSignInHung(ctx context.Context, p Provider, cli, dir, host string, err error) bool {
	if !errors.Is(err, errTimedOut) || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInWait)
	defer cancel()
	args := []string{"auth", "status", "--hostname=" + host}
	if p == ProviderAzureDevOps {
		args = []string{"account", "show", "--output=none", "--only-show-errors"}
	}
	_, err = runCLI(ctx, p, cli, dir, args...)
	return errors.Is(err, errTimedOut)
}

// RemoteHosts is what the remotes of some repositories need to be signed in to.
type RemoteHosts struct {
	// SignIns has each host that Git reaches over HTTP once.
	SignIns []SignIn
	// Providers has the hosts of each provider, however Git reaches them.
	Providers map[Provider][]string
}

// ReadRemoteHosts reads the remotes of the repositories in dirs. It asks no
// host, and passes over a folder that is not a repository on this machine.
func ReadRemoteHosts(ctx context.Context, dirs []string) RemoteHosts {
	out := RemoteHosts{Providers: map[Provider][]string{}}
	seen := map[string]bool{}
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		// insteadOf and pushInsteadOf are applied in what this prints.
		text, err := git(ctx, dir, "remote", "-v")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(text, "\n") {
			_, address, _ := strings.Cut(line, "\t")
			for _, kind := range []string{" (fetch)", " (push)"} {
				if at := strings.LastIndex(address, kind); at >= 0 {
					address = address[:at]
				}
			}
			if s, ok := signInAt(dir, address); ok && !seen[s.Host] {
				seen[s.Host] = true
				out.SignIns = append(out.SignIns, s)
			}
			host := remoteHost(address)
			if p := DetectProvider(address); p != "" && !slices.Contains(out.Providers[p], host) {
				out.Providers[p] = append(out.Providers[p], host)
			}
		}
	}
	return out
}

// RemoteHostNames are the hosts of a repository's remotes, however Git reaches
// them. None when dir is no repository on this machine.
func RemoteHostNames(ctx context.Context, dir string) []string {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil
	}
	text, err := git(ctx, dir, "remote", "-v")
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		_, address, _ := strings.Cut(line, "\t")
		if at := strings.LastIndex(address, " ("); at >= 0 {
			address = address[:at]
		}
		if host := remoteHost(address); host != "" && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}
