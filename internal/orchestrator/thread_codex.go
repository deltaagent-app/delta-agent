package orchestrator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Codex writes Agent replies through its app server, in the jail Claude Code
// has (thread_jail.go) and in an isolated thread (transcript.CodexChat). Why
// that is the only way, and what it rests on: docs/runtime-model.md (Other
// agent CLIs). Never use `codex exec`: it keeps Codex's own tools.
//
// It runs only where a person chose it. The turn's tools go over its standard
// input and output, so the jail holds no credential for them.

const (
	codexChatHome = "/chat/.codex"
	// codexSignInMargin is how long a sign-in has to last beyond the longest
	// the turn may take. Codex renews one that is about to expire, which it
	// cannot do in the jail.
	codexSignInMargin = 10 * time.Minute
)

// codexSandbox is Codex's app server in the jail. A distribution's build
// links to more libraries than Claude Code does.
func codexSandbox(binary string) ([]string, error) {
	args, lib, err := chatJail(binary, "/codex")
	if err != nil {
		return nil, err
	}
	if args, err = bindLinked(args, binary, lib); err != nil {
		return nil, err
	}
	return append(args, "--", "/codex", "app-server", "-c", "analytics.enabled=false"), nil
}

// codexSignIn is a ChatGPT sign-in for the jail.
type codexSignIn struct {
	// file is the auth.json to use there.
	file []byte
	// secrets are the values in it to keep out of what is stored.
	secrets []maskedValue
}

// readCodexSignIn makes a temporary copy of the sign-in in Codex's home: what
// answers now, without the refresh token. That one can be used once, so a copy
// that renewed itself would sign the person's own Codex out. It fails when the
// copy would not last until then: the person has to use Codex once, which
// renews the original. A sign-in with an API key was never tried in the jail
// and is not used.
func readCodexSignIn(home string, until time.Time) (*codexSignIn, error) {
	if home == "" {
		return nil, errTurnCredentials
	}
	f, err := os.Open(filepath.Join(home, "auth.json"))
	if err != nil {
		return nil, errTurnCredentials
	}
	defer f.Close()
	var own struct {
		Mode   string `json:"auth_mode"`
		APIKey string `json:"OPENAI_API_KEY"`
		Tokens struct {
			ID      string `json:"id_token"`
			Access  string `json:"access_token"`
			Account string `json:"account_id"`
		}
	}
	if json.NewDecoder(io.LimitReader(f, 256<<10)).Decode(&own) != nil || own.APIKey != "" || own.Mode != "" && own.Mode != "chatgpt" ||
		own.Tokens.ID == "" || !tokenExpiry(own.Tokens.Access).After(until) {
		return nil, errTurnCredentials
	}
	// last_refresh is now, so that Codex does not try to renew it by age.
	file, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "last_refresh": time.Now().UTC().Format(time.RFC3339),
		"tokens": map[string]string{"id_token": own.Tokens.ID, "access_token": own.Tokens.Access, "refresh_token": "", "account_id": own.Tokens.Account},
	})
	if err != nil {
		return nil, errTurnCredentials
	}
	return &codexSignIn{file: file, secrets: []maskedValue{{own.Tokens.Access, "Codex"}, {own.Tokens.ID, "Codex"}}}, nil
}

// tokenExpiry is when a JWT expires, by what it says itself; the zero time
// when it does not say.
func tokenExpiry(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct{ Exp int64 }
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

// codexSignedIn reports whether a turn on run could sign in now.
func codexSignedIn(run *chatRun) bool {
	_, err := readCodexSignIn(codexHome(), time.Now().Add(run.timeout()+codexSignInMargin))
	return err == nil
}

// codexInstructions are step's for the two places Codex has for them, neither
// of which may be empty: the rules about the data in the input apart, and all
// others, those after them too (stepFor), as the base. A step without such rules
// has no tools and is told so once more.
func codexInstructions(step chatStep) (base, developer string) {
	if before, after, ok := strings.Cut(step.instructions, dataInstructions); ok {
		return before + after, dataInstructions
	}
	return step.instructions, noToolsInstructions
}

// codexChatArgs is empty but in a test, which points Codex at a model of its
// own.
var codexChatArgs []string

// runCodexTurn is runClaudeTurn on Codex.
func (o *Orchestrator) runCodexTurn(ctx context.Context, history []turnText, emit func(string)) (reply string, usage *model.Usage, err error) {
	defer func() { o.logTurnRefusal(ctx, err) }()
	if err := o.jailAllowed(transcript.AgentCodex); err != nil {
		return "", nil, err
	}
	run, step := chatRunFrom(ctx), turnStep(ctx)
	if err := o.checkTurnLimit(ctx, run); err != nil {
		return "", nil, err
	}
	if err := refuseUnresolvedModel(run.model); err != nil {
		return "", nil, err
	}
	signIn, err := readCodexSignIn(codexHome(), time.Now().Add(run.timeout()+codexSignInMargin))
	if err != nil {
		return "", nil, err
	}
	binary, err := o.jailBinary(transcript.AgentCodex, "Codex")
	if err != nil {
		return "", nil, err
	}
	args, err := codexSandbox(binary)
	if err != nil {
		return "", nil, err
	}
	chat := transcript.CodexChat{Model: run.model, Effort: run.effort, Prices: o.prices, Limit: maxThreadReply}
	chat.Base, chat.Developer = codexInstructions(step)
	if step.server.Server != "" {
		tools := turnToolsFrom(ctx)
		if tools == nil {
			return "", nil, turnIsolation("a step with tools has no turn")
		}
		for _, t := range tools.List() {
			chat.Tools = append(chat.Tools, transcript.CodexTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
		chat.Call = func(name string, input json.RawMessage) (string, bool) { return tools.Call(ctx, name, input) }
	}
	input, err := turnStdin(history)
	if err != nil {
		return "", nil, err
	}
	chat.Input = string(input)
	mask := newSecretMasker(signIn.secrets)
	chat.Began = func(exact string) { run.ran.Model = mask.Mask(exact) }
	var last time.Time
	chat.Emit = func(draft string) {
		if time.Since(last) >= 100*time.Millisecond {
			last = time.Now()
			emit(mask.Mask(draft))
		}
	}
	j, err := o.startJail(ctx, jailRun{name: "Codex", args: append(args, codexChatArgs...),
		// There is no refresh token to send. Should Codex try all the same,
		// it is told no here, not by OpenAI: the route takes nothing but a
		// running turn's credential.
		env: []string{"HOME=/chat", "PATH=/nonexistent", "CODEX_HOME=" + codexChatHome,
			"CODEX_REFRESH_TOKEN_URL_OVERRIDE=" + o.platformBaseURL() + TurnToolsPath},
		files: []jailFile{{codexChatHome + "/auth.json", signIn.file}}})
	if err != nil {
		return "", nil, err
	}
	reply, usage, err = chat.Write(j.stdout, j.stdin)
	if usage != nil {
		usage.Model = mask.Mask(usage.Model)
	}
	switch {
	case errors.Is(err, transcript.ErrCodexSurface):
		err = turnIsolation("Codex did not keep to the isolated thread of this reply: %w", err)
	case errors.Is(err, transcript.ErrCodexSignIn):
		err = errTurnCredentials
	case errors.Is(err, transcript.ErrCodexLimit):
		err = errTurnLimit
	}
	err = j.end(err, true, errors.Is(err, transcript.ErrCodexNoThread), mask)
	return mask.Mask(reply), usage, err
}
