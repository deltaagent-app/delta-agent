package orchestrator

import (
	"bytes"
	"context"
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

// A clarifying question ends with its answer options as a short bulleted
// list: the Agent chat offers them as replies to pick (suggestedReplies in
// web/src/lib/agentChat.ts reads that shape). Recommended work comes as a
// numbered list with a bold title and a nested "Done when:" bullet per item,
// which the chat prefills issue drafts from (recommendations, same file).
const chatInstructions = "You are a conversational assistant. The input is a JSON conversation in chronological order. Answer its last user message. Ask a question if clarification is needed; when the likely answers are few, end your reply with the question followed by two to five short answer options as a bulleted list, with nothing after it. When you recommend concrete pieces of work someone could take on, give them as a numbered list: start each item with a short bold title, then a sentence of context if it helps, then a nested bullet starting \"Done when:\" that says how to tell the work is finished."

// noToolsInstructions ends them for a step without tools; one with tools
// gets actionInstructions (thread_actions.go).
const noToolsInstructions = " You have no tools, file access or ability to perform actions."

// dataInstructions explain the parts the server may add to the input.
const dataInstructions = agentInstructions + sourceInstructions + fileInstructions + webInstructions

// chatLogin is the credential of the run's account, and only of that one:
// the sign-in Delta Agent holds for it, else the access token in its config
// folder. Never copy rotating refresh credentials or expose a real home to
// the child. An expired login needs refresh in Claude; no other account's
// stands in for it.
func (o *Orchestrator) chatLogin(ctx context.Context, run *chatRun) (string, string, error) {
	l, err := o.heldClaudeLogin(ctx, run.task(), model.Run{})
	if err != nil {
		return "", "", errTurnCredentials
	}
	if l != nil {
		if l.method == model.LoginAPIKey {
			return envAnthropicAPIKey, l.env[envClaudeAPIKey], nil
		}
		return envClaudeOAuthToken, l.env[envClaudeOAuthToken], nil
	}
	token := claudeAccessToken(run.account.ConfigDir)
	if token == "" {
		return "", "", errTurnCredentials
	}
	return envClaudeOAuthToken, token, nil
}

// claudeAccessToken is the access token a config folder is signed in with,
// or empty when it has none that is still valid.
func claudeAccessToken(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(dir, claudeCredentialsName))
	if err != nil {
		return ""
	}
	defer f.Close()
	var creds struct {
		OAuth struct {
			AccessToken string
			ExpiresAt   int64
		} `json:"claudeAiOauth"`
	}
	if json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&creds) != nil || creds.OAuth.ExpiresAt <= time.Now().UnixMilli() {
		return ""
	}
	return creds.OAuth.AccessToken
}

// chatSignedIn reports whether chatLogin has something to sign in with,
// without opening a held sign-in or asking whose it is.
func (o *Orchestrator) chatSignedIn(ctx context.Context, account model.ClaudeAccount) bool {
	if _, err := o.st.GetAgentLogin(ctx, transcript.AgentClaude, account.ID); err == nil {
		return true
	}
	return claudeAccessToken(account.ConfigDir) != ""
}

// chatStep is one kind of jailed Claude Code call: the tools it has and the
// instructions it runs under.
type chatStep struct {
	// tools is the built-in tool it may use, if any, and server the tools
	// of this server it may call, if any.
	tools        string
	server       transcript.ClaudeTools
	instructions string
	// model and effort are Claude Code's --model and --effort; empty is its
	// own default. claudeChat fills them from the run, except an effort the
	// step sets itself.
	model, effort string
}

var (
	// answerStep writes a report. It has no tools, whatever it carries:
	// files, Work data and web pages reach it as data only.
	answerStep = chatStep{instructions: chatInstructions + noToolsInstructions + dataInstructions}
	// actStep writes a reply and may act in Work through Delta Agent's own
	// tools, and only those. The server decides on every call what it may
	// do (thread_actions.go), so what the turn carries stays data here too.
	actStep = chatStep{server: claudeTools(), instructions: chatInstructions + actionInstructions + dataInstructions}
	// autopilotStep is actStep for an agent that was on Autopilot when the
	// turn began: it can finish a task too (thread_finish_action.go).
	autopilotStep = chatStep{server: autopilotTools(), instructions: chatInstructions + actionInstructions + finishInstructions + dataInstructions}
	// searchStep looks for pages when the thread's web research is on. Its
	// one tool runs at the provider, so it fetches nothing from this host;
	// WebFetch, which would, is never given. Picking pages needs no long
	// thought, whatever effort the thread has.
	searchStep = chatStep{tools: "WebSearch", instructions: searchInstructions, effort: "low"}
)

// stepFor is the step of a turn with these tools: what it is told about closing
// a task follows what the person lets the agent do (thread_close_action.go).
func stepFor(t *TurnTools) chatStep {
	step := actStep
	if t.autopilot {
		step = autopilotStep
	}
	if t.closes {
		step.instructions += closeInstructions
	} else {
		step.instructions += proposeCloseInstructions
	}
	if t.pushes {
		step.instructions += pushInstructions
	} else {
		step.instructions += proposePushInstructions
	}
	if t.pulls {
		step.instructions += pullInstructions
	} else {
		step.instructions += proposePullInstructions
	}
	if t.closesIssues {
		step.instructions += closeIssueInstructions
	} else {
		step.instructions += proposeCloseIssueInstructions
	}
	return step
}

// jailMCPConfig is where a step with tools finds their server and its
// credential inside the jail.
const jailMCPConfig = "/mcp.json"

// chatSandbox is Claude Code's command in the jail (chatJail).
//
// --safe-mode keeps every customisation out, and with it the MCP server a
// step with tools needs. That step runs without it: the jail holds no
// settings, plugins or skills to load, and the reply stream is refused
// unless it advertises exactly the step's tools (transcript.ClaudeTools).
func chatSandbox(binary string, step chatStep) ([]string, error) {
	args, _, err := chatJail(binary, "/claude")
	if err != nil {
		return nil, err
	}
	args = append(args, "--", "/claude", "-p", "--restricted", "--tools", step.tools, "--disable-slash-commands", "--strict-mcp-config",
		"--no-session-persistence", "--permission-mode", "dontAsk", "--system-prompt", step.instructions, "--verbose", "--output-format", "stream-json", "--include-partial-messages")
	if err := refuseUnresolvedModel(step.model); err != nil {
		return nil, err
	}
	args = append(args, modelArgs(transcript.AgentClaude, step.model, step.effort)...)
	if step.tools != "" {
		// dontAsk denies a tool that is not allowed by name.
		args = append(args, "--allowedTools", step.tools)
	}
	if step.server.Server != "" {
		args = append(args, "--mcp-config", jailMCPConfig, "--allowedTools", strings.Join(step.server.Names(), ","))
	} else {
		args = append(args, "--safe-mode")
	}
	return args, nil
}

// turnStep is the step a reply is written as: the one ctx carries
// (setupStep), else by the tools it carries for the turn, if any.
func turnStep(ctx context.Context) chatStep {
	if own, ok := ctx.Value(chatStepKey{}).(chatStep); ok {
		return own
	} else if tools := turnToolsFrom(ctx); tools != nil {
		return stepFor(tools)
	}
	return answerStep
}

// runClaudeTurn writes the reply to history, with the tools ctx carries for
// the turn, if any, or as the step ctx carries (setupStep).
func (o *Orchestrator) runClaudeTurn(ctx context.Context, history []turnText, emit func(string)) (string, *model.Usage, error) {
	step := turnStep(ctx)
	var reply string
	var usage *model.Usage
	err := o.claudeChat(ctx, step, history, func(stdout io.Reader, mask *secretMasker) error {
		var last time.Time
		var err error
		began := func(exact string) { chatRunFrom(ctx).ran.Model = mask.Mask(exact) }
		reply, usage, err = transcript.ReadClaudeTurn(stdout, o.prices, maxThreadReply, step.server, began, func(draft string) {
			if time.Since(last) >= 100*time.Millisecond {
				last = time.Now()
				emit(mask.Mask(draft))
			}
		})
		reply = mask.Mask(reply)
		if usage != nil {
			usage.Model = mask.Mask(usage.Model)
		}
		if errors.Is(err, transcript.ErrClaudeSurface) {
			return turnIsolation("Claude Code did not come up with exactly the tools of this reply: %w", err)
		}
		return err
	})
	return reply, usage, err
}

// runClaudeSearch lets Claude look for pages with the provider's web search
// and pick the ones to read. What it found before an error still returns.
func (o *Orchestrator) runClaudeSearch(ctx context.Context, history []turnText, onQuery func(string)) (transcript.ClaudeSearch, error) {
	var found transcript.ClaudeSearch
	err := o.claudeChat(ctx, searchStep, history, func(stdout io.Reader, mask *secretMasker) error {
		var err error
		found, err = transcript.ReadClaudeSearch(stdout, o.prices, maxResearchQueries, func(q string) { onQuery(mask.Mask(q)) })
		for i := range found.Queries {
			found.Queries[i] = mask.Mask(found.Queries[i])
		}
		return err
	})
	return found, err
}

// claudeChat runs one step in the jail with history on stdin and hands its
// output to read, with the masker of the credentials it ran with.
func (o *Orchestrator) claudeChat(ctx context.Context, step chatStep, history []turnText, read func(io.Reader, *secretMasker) error) (err error) {
	defer func() { o.logTurnRefusal(ctx, err) }()
	if err := o.jailAllowed(transcript.AgentClaude); err != nil {
		return err
	}
	run := chatRunFrom(ctx)
	step.model = run.model
	if step.effort == "" {
		step.effort = run.effort
	}
	if err := o.checkTurnLimit(ctx, run); err != nil {
		return err
	}
	key, value, err := o.chatLogin(ctx, run)
	if err != nil || value == "" {
		return errTurnCredentials
	}
	binary, err := o.jailBinary(transcript.AgentClaude, "Claude Code")
	if err != nil {
		return err
	}
	args, err := chatSandbox(binary, step)
	if err != nil {
		return err
	}
	start := jailRun{name: "Claude Code", args: args,
		env: []string{"HOME=/chat", "PATH=/nonexistent", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", key + "=" + value}}
	secrets := []maskedValue{{value, "Claude"}}
	if step.server.Server != "" {
		tools := turnToolsFrom(ctx)
		if tools == nil {
			return turnIsolation("a step with tools has no turn")
		}
		mcp, err := tools.mcpConfig()
		if err != nil {
			return turnIsolation("its tools: %w", err)
		}
		start.files = []jailFile{{jailMCPConfig, mcp}}
		secrets = append(secrets, maskedValue{tools.token, "Delta Agent"})
	}
	// User input is data on stdin. Prevent CLI @file expansion and
	// leading slash commands, even inside pasted text: turnStdin escapes
	// every @ and caps the input at maxTurnStdin after escaping.
	input, err := turnStdin(history)
	if err != nil {
		return err
	}
	start.stdin = bytes.NewReader(input)
	mask := newSecretMasker(secrets)
	j, err := o.startJail(ctx, start)
	if err != nil {
		return err
	}
	usage := &chatUsageTap{}
	account := firstNonEmpty(run.account.ID, DefaultClaudeAccountID)
	held := o.heldClaudeMethods(ctx)[account] != ""
	started := time.Now()
	err = read(io.TeeReader(j.stdout, usage), mask)
	if len(usage.windows) > 0 {
		o.saveClaudeUsage(context.WithoutCancel(ctx), o.localHost(), account, held, started, time.Now(), usage.windows)
	}
	return j.end(err, false, errors.Is(err, transcript.ErrClaudeNoInit), mask)
}
