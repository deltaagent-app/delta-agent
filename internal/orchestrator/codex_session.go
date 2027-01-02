package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/transcript"
)

// codexReviewer has a person, not Codex itself, answer what it asks, whatever
// the user's own configuration says.
const codexReviewer = "user"

// codexBridged is Codex over `codex app-server` (model.TransportAppServer).
type codexBridged struct{}

func (codexBridged) name() string { return "Codex" }
func (codexBridged) kind() string { return transcript.AgentCodex }

func (codexBridged) spec(args []string) (agentbridge.Spec, error) {
	l, err := codexLaunchOf(args)
	// Codex offers its question tool outside plan mode only with this
	// feature on.
	return agentbridge.Spec{
		Args: append([]string{"app-server", "-c", "features.default_mode_request_user_input=true"}, l.Args...),
	}, err
}

func (codexBridged) ask(req agentbridge.Request, pages *askPages) *agentAsk {
	return codexAskOf(req, pages)
}

func (codexBridged) limited(st agentbridge.State) bool {
	return st.Last != nil && st.Last.ErrorKind == "usageLimitExceeded"
}

func (codexBridged) noted(context.Context, *bridgeSession, agentbridge.State) {}

func (codexBridged) send(ctx context.Context, s *bridgeSession, c *agentbridge.Client, text string) error {
	s.mu.Lock()
	policy := s.kept.Policy
	s.mu.Unlock()
	params := map[string]any{
		"threadId":      c.State().Thread,
		"input":         []map[string]any{{"type": "text", "text": text}},
		"sandboxPolicy": policy.Sandbox, "approvalsReviewer": codexReviewer,
	}
	if policy.Approval != nil {
		params["approvalPolicy"] = policy.Approval
	}
	return c.Call(ctx, "turn/start", params, nil)
}

// codexLaunch is a run's terminal arguments in the terms of app-server.
type codexLaunch struct {
	Args     []string // for app-server itself: -c settings
	Resume   string
	Model    string
	Sandbox  string // as -s takes it; "" is the user's own setting
	Approval string // as -a takes it; "" likewise
}

// codexLaunchOf translates the arguments of the terminal app. One it does not
// know fails the start: it might be what confines the run.
func codexLaunchOf(args []string) (codexLaunch, error) {
	var l codexLaunch
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == codexNoDaemonFlag {
			continue
		}
		i++
		if i >= len(args) {
			return l, fmt.Errorf("codex app-server: argument %q is not known here", arg)
		}
		switch arg {
		case "resume":
			l.Resume = args[i]
		case "-c":
			l.Args = append(l.Args, "-c", args[i])
		case "-m":
			l.Model = args[i]
		case "-s":
			l.Sandbox = args[i]
		case "-a":
			l.Approval = args[i]
		default:
			return l, fmt.Errorf("codex app-server: argument %q is not known here", arg)
		}
	}
	return l, nil
}

// codexPolicy is what every turn of a run may do. It goes along with each
// turn: a thread started with write access makes Codex record the folder as
// trusted in the user's configuration, which nobody asked for.
type codexPolicy struct {
	Sandbox  map[string]any  `json:"sandbox"`
	Approval json.RawMessage `json:"approval,omitempty"`
}

// codexConfig is the part of Codex's effective configuration a run without a
// permission mode of its own goes by.
type codexConfig struct {
	SandboxMode        string          `json:"sandbox_mode"`
	ApprovalPolicy     json.RawMessage `json:"approval_policy"`
	DefaultPermissions json.RawMessage `json:"default_permissions"`
	Workspace          struct {
		WritableRoots   []string `json:"writable_roots"`
		Network         bool     `json:"network_access"`
		ExcludeTmpdir   bool     `json:"exclude_tmpdir_env_var"`
		ExcludeSlashTmp bool     `json:"exclude_slash_tmp"`
	} `json:"sandbox_workspace_write"`
	Projects map[string]struct {
		Trust string `json:"trust_level"`
	} `json:"projects"`
}

// codexPolicyOf is the policy of a launch under cfg. Where neither names a
// sandbox it is Codex's own default: writing in a folder the user trusts
// (one of folders), reading anywhere else.
func codexPolicyOf(l codexLaunch, cfg codexConfig, folders ...string) (codexPolicy, error) {
	var p codexPolicy
	mode := l.Sandbox
	if mode == "" {
		if raw := string(cfg.DefaultPermissions); raw != "" && raw != "null" {
			return p, errors.New("Codex's own setting default_permissions cannot be carried over to codex app-server: choose a permission mode for the task")
		}
		mode = cfg.SandboxMode
	}
	if mode == "" {
		mode = "read-only"
		for _, folder := range folders {
			if cfg.Projects[folder].Trust == "trusted" {
				mode = "workspace-write"
			}
		}
	}
	switch mode {
	case "read-only":
		p.Sandbox = map[string]any{"type": "readOnly", "networkAccess": false}
	case "workspace-write":
		w := cfg.Workspace
		roots := w.WritableRoots
		if roots == nil {
			roots = []string{}
		}
		p.Sandbox = map[string]any{
			"type": "workspaceWrite", "writableRoots": roots, "networkAccess": w.Network,
			"excludeTmpdirEnvVar": w.ExcludeTmpdir, "excludeSlashTmp": w.ExcludeSlashTmp,
		}
	case "danger-full-access":
		p.Sandbox = map[string]any{"type": "dangerFullAccess"}
	default:
		return p, fmt.Errorf("codex app-server: sandbox mode %q is not known here", mode)
	}
	p.Approval = cfg.ApprovalPolicy
	if l.Approval != "" {
		p.Approval, _ = json.Marshal(l.Approval)
	}
	if string(p.Approval) == "null" {
		p.Approval = nil
	}
	return p, nil
}

// open starts the conversation, or opens the one to resume. It starts
// read-only and never leaves it to Codex who approves: what a turn may do
// goes along with the turn. An answer that says otherwise fails the start.
func (codexBridged) open(ctx context.Context, s *bridgeSession, c *agentbridge.Client, start agentLaunch) error {
	l, err := codexLaunchOf(start.params.Args)
	if err != nil {
		return err
	}
	cwd, repo := workspaceCwd(start.task, start.run), start.task.RepoPath
	ctx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
	defer cancel()
	var cfg struct {
		Config codexConfig `json:"config"`
	}
	if err := c.Call(ctx, "config/read", map[string]any{"cwd": cwd, "includeLayers": false}, &cfg); err != nil {
		return fmt.Errorf("read Codex's configuration: %w", err)
	}
	policy, err := codexPolicyOf(l, cfg.Config, cwd, repo)
	if err != nil {
		return err
	}
	if err := s.keep(ctx, c, bridgeKept{Policy: policy}); err != nil {
		return err
	}
	method := "thread/start"
	params := map[string]any{"cwd": cwd, "sandbox": "read-only", "approvalsReviewer": codexReviewer}
	if l.Model != "" {
		params["model"] = l.Model
	}
	if policy.Approval != nil {
		params["approvalPolicy"] = policy.Approval
	}
	if l.Resume != "" {
		method = "thread/resume"
		params["threadId"], params["excludeTurns"] = l.Resume, true
	}
	var got struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Reviewer string `json:"approvalsReviewer"`
		Approval any    `json:"approvalPolicy"`
		Sandbox  struct {
			Type string `json:"type"`
		} `json:"sandbox"`
	}
	if err := c.Call(ctx, method, params, &got); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	var wanted any
	if policy.Approval != nil {
		_ = json.Unmarshal(policy.Approval, &wanted)
	}
	wantName, named := wanted.(string)
	switch {
	case got.Thread.ID == "":
		return fmt.Errorf("%s: Codex named no conversation", method)
	case l.Resume != "" && got.Thread.ID != l.Resume:
		return fmt.Errorf("%s: Codex opened another conversation than %s", method, l.Resume)
	case got.Sandbox.Type != "readOnly":
		return fmt.Errorf("%s: Codex did not take the sandbox (it uses %q)", method, got.Sandbox.Type)
	case got.Reviewer != codexReviewer:
		return fmt.Errorf("%s: Codex would let %q answer its requests instead of a person", method, got.Reviewer)
	case named && got.Approval != wantName:
		return fmt.Errorf("%s: Codex did not take the approval policy %q (it uses %v)", method, wantName, got.Approval)
	}
	return nil
}

func (codexBridged) interrupt(ctx context.Context, c *agentbridge.Client, st agentbridge.State) error {
	if st.Turn == "" {
		return nil
	}
	err := c.Call(ctx, "turn/interrupt", map[string]any{"threadId": st.Thread, "turnId": st.Turn}, nil)
	if now := c.State(); err != nil && now.Turn != st.Turn {
		return nil // it ended by itself just before
	}
	return err
}
