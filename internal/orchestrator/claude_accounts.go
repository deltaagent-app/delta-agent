package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// DefaultClaudeAccountID names the implicit account under ~/.claude. It is
// synthesised on every list; deleting it is refused.
const DefaultClaudeAccountID = "default"

// claudeCredentialsName is the Claude Code credential file inside a config
// directory. Its presence is shown as "signed in"; it is not required to add an
// account, because a machine may sign in through another mechanism.
const claudeCredentialsName = ".credentials.json"

// ClaudeAccountInput is the create payload for an additional Claude account.
// ConfigDir is optional: empty adds an account that uses the default ~/.claude
// config and must run with a stored sign-in, in which case Label is required.
type ClaudeAccountInput struct {
	Label     string `json:"label"`
	ConfigDir string `json:"config_dir"`
}

// ListClaudeAccounts returns the default account followed by every additional
// account the user added. The default account always points at ~/.claude.
// SignedIn is true when the account has local credentials or a stored sign-in.
func (o *Orchestrator) ListClaudeAccounts(ctx context.Context) ([]model.ClaudeAccount, error) {
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := o.st.ListAgentLogins(ctx)
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(stored))
	for _, r := range stored {
		if r.Kind == transcript.AgentClaude && strings.TrimSpace(r.Method) != "" {
			held[r.Account] = true
		}
	}
	probe, cancel := limits.ClaudeKeychainProbe(ctx)
	defer cancel()
	for i, account := range accounts {
		accounts[i].SignedIn = held[account.ID] || claudeSignedIn(account.ConfigDir, account.Default, probe)
	}
	return accounts, nil
}

// ClaudeAccountConfigs lists accounts without probing credentials. Background
// consumers such as transcript discovery only need the account directories.
func (o *Orchestrator) ClaudeAccountConfigs(ctx context.Context) ([]model.ClaudeAccount, error) {
	stored, err := o.st.ListClaudeAccounts(ctx)
	if err != nil {
		return nil, err
	}
	return append([]model.ClaudeAccount{defaultClaudeAccount()}, stored...), nil
}

// CreateClaudeAccount validates and stores an additional Claude account. When
// a config directory is given, it is expanded from ~ and must be an existing
// directory; it may be shared with the default account or another entry because
// a stored API key is authoritative, so one directory without its own sign-in
// can serve several accounts. An account without a config directory uses the
// default ~/.claude config, requires a label because no directory names it, and
// needs a stored API key before any run can start.
func (o *Orchestrator) CreateClaudeAccount(ctx context.Context, in ClaudeAccountInput) (*model.ClaudeAccount, error) {
	dir, err := claudeAccountFolder(in.ConfigDir)
	if err != nil {
		return nil, err
	}

	label := strings.TrimSpace(in.Label)
	if dir == "" {
		if label == "" {
			return nil, fmt.Errorf("%w: label is required when config_dir is empty", ErrInvalid)
		}
	} else if label == "" {
		label = defaultClaudeAccountLabel(dir)
	}
	account := model.ClaudeAccount{
		ID:        newID("cacct_"),
		Label:     label,
		ConfigDir: dir,
	}
	if err := o.st.CreateClaudeAccount(ctx, account); err != nil {
		return nil, err
	}
	probe, cancel := limits.ClaudeKeychainProbe(ctx)
	defer cancel()
	account.SignedIn = claudeSignedIn(account.ConfigDir, false, probe)
	return &account, nil
}

// claudeAccountFolder is an account's config directory as entered, expanded
// from ~; "" stays "". It must exist.
func claudeAccountFolder(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	dir := config.Expand(raw)
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("%w: config_dir %s: %v", ErrInvalid, dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: config_dir %s is not a directory", ErrInvalid, dir)
	}
	return filepath.Clean(dir), nil
}

// ClaudeAccountFolderInput gives an account without a config directory one.
type ClaudeAccountFolderInput struct {
	ConfigDir string `json:"config_dir"`
}

// SetClaudeAccountFolder gives an added account without a config directory the
// folder Claude Code is signed in to for it. Its tasks take the folder, with
// their conversations, when they start next (adoptClaudeFolder). An account
// that has a folder keeps it: its tasks' transcripts are there.
func (o *Orchestrator) SetClaudeAccountFolder(ctx context.Context, id string, in ClaudeAccountFolderInput) (*model.ClaudeAccount, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == DefaultClaudeAccountID {
		return nil, fmt.Errorf("%w: the default Claude account always uses ~/.claude", ErrInvalid)
	}
	account, err := o.st.GetClaudeAccount(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: Claude account %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	dir, err := claudeAccountFolder(in.ConfigDir)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, fmt.Errorf("%w: config_dir is required", ErrInvalid)
	}
	if err := o.st.SetClaudeAccountFolder(ctx, id, dir); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, conflict("Claude account %s already has a config directory", account.Label)
		}
		return nil, err
	}
	o.bus.Publish(events.Event{Type: events.AgentLoginUpdated})
	accounts, err := o.ListClaudeAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range accounts {
		if a.ID == id {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("%w: Claude account %s", ErrNotFound, id)
}

// DeleteClaudeAccount removes an additional account, and the sign-in Delta Agent
// held for it. Tasks that already used it keep their resolved config
// directory, so removal cannot break existing work; a config-less account's
// tasks cannot start anymore because their stored sign-in is gone. Template or
// profile defaults that still name it are revalidated at task creation and
// refuse new work until the human clears or replaces the default.
func (o *Orchestrator) DeleteClaudeAccount(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || id == DefaultClaudeAccountID {
		return fmt.Errorf("%w: the default Claude account cannot be removed", ErrInvalid)
	}
	if err := o.st.DeleteClaudeAccount(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: Claude account %s", ErrNotFound, id)
		}
		return err
	}
	o.dropAgentLogin(ctx, transcript.AgentClaude, id)
	if err := o.st.DeleteAgentAccountDefault(ctx, transcript.AgentClaude, id); err != nil {
		o.log.Warn("remove the default platform of a removed Claude account", "account", id, "err", err)
	}
	if err := o.st.DeleteClaudeRunUsage(ctx, id); err != nil {
		o.log.Warn("remove the plan usage of a removed Claude account", "account", id, "err", err)
	}
	return nil
}

// normalizeAgentAccountID trims a task-level account id and maps the implicit
// default account to the empty value stored on tasks. Template/profile pins use
// the literal "default" so they can distinguish a pin from no pin.
func normalizeAgentAccountID(id string) string {
	id = strings.TrimSpace(id)
	if id == DefaultClaudeAccountID {
		return ""
	}
	return id
}

// runsOnClaudeAccount reports whether a task of kind on model mdl runs on a
// Claude account: a Claude Code task, or an OpenCode task on a Claude Agent
// model, which drives Claude Code (opencode_providers.go). Only those take
// agent_account, and their runs get the account's config directory and held
// sign-in.
func runsOnClaudeAccount(kind, mdl string) bool {
	kind = strings.TrimSpace(kind)
	return kind == transcript.AgentClaude || opencodeOnClaudeAgent(kind, mdl)
}

// errAccountNeedsClaude refuses agent_account on a task, template or profile
// that does not run on a Claude account.
func errAccountNeedsClaude() error {
	return fmt.Errorf("%w: agent_account requires agent_kind %q, or %q with a %s/<model> model",
		ErrInvalid, transcript.AgentClaude, transcript.AgentOpenCode, opencodeClaudeAgent.ID)
}

// validateDefaultAgentAccount validates a template/profile account pin. An
// empty value leaves the layer unpinned; "default" is an explicit pin on the
// implicit account and is preserved literally. Both an explicit Default and a
// named account only belong to a layer that runs on a Claude account
// (runsOnClaudeAccount), and a named account must exist. Stored pins are
// revalidated when a task is created, so deleting an account refuses new
// work instead of silently moving it to different credentials.
func (o *Orchestrator) validateDefaultAgentAccount(ctx context.Context, kind, mdl, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", nil
	}
	if !runsOnClaudeAccount(kind, mdl) {
		return "", errAccountNeedsClaude()
	}
	if id == DefaultClaudeAccountID {
		return id, nil
	}
	if _, err := o.claudeAccount(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// dropStaleAgentAccount clears a stored account when an update moves the agent
// kind or model off a Claude account without naming a replacement.
func dropStaleAgentAccount(newKind, newModel string, in *string, account *string) {
	if in == nil && !runsOnClaudeAccount(newKind, newModel) {
		*account = ""
	}
}

// agentAccountLayer is a template's or profile's Claude account pin. Empty
// means no pin; "default" is an explicit pin on the implicit account.
type agentAccountLayer struct {
	kind    string
	account string
}

// resolveAgentAccount picks the account for a new task. An explicit task value
// wins, including empty for the default account. Otherwise the first same-kind
// layer that names a pin wins (template, then profile), then a same-kind parent.
// An empty layer defers; a layer naming "default" is a real pin and is
// normalised to the task's empty account id only after it has been selected.
func resolveAgentAccount(kind string, req *string, parent *model.Task, layers ...agentAccountLayer) string {
	if req != nil {
		return normalizeAgentAccountID(*req)
	}
	for _, layer := range layers {
		if strings.TrimSpace(layer.kind) != kind {
			continue
		}
		account := strings.TrimSpace(layer.account)
		if account == "" {
			continue
		}
		return normalizeAgentAccountID(account)
	}
	if parent != nil && parent.AgentKind == kind {
		return normalizeAgentAccountID(parent.AgentAccount)
	}
	return ""
}

// claudeAccount returns the account named by id, or the default account when id
// is empty. It is used at task creation to resolve the config directory.
func (o *Orchestrator) claudeAccount(ctx context.Context, id string) (model.ClaudeAccount, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == DefaultClaudeAccountID {
		return defaultClaudeAccount(), nil
	}
	account, err := o.st.GetClaudeAccount(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.ClaudeAccount{}, fmt.Errorf("%w: Claude account %s", ErrInvalid, id)
		}
		return model.ClaudeAccount{}, err
	}
	return *account, nil
}

// defaultClaudeAccount is the implicit account for this machine.
func defaultClaudeAccount() model.ClaudeAccount {
	dir := defaultClaudeConfigDir()
	return model.ClaudeAccount{
		ID:        DefaultClaudeAccountID,
		Label:     "Default",
		ConfigDir: dir,
		Default:   true,
	}
}

// defaultClaudeConfigDir is the default account's home. It is always
// ~/.claude; other accounts are added explicitly and keep their own directory.
func defaultClaudeConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

type claudeKeychainProbe func(dir string, isDefault bool) bool

// claudeSignedIn reports whether the host account has local credentials.
func claudeSignedIn(dir string, isDefault bool, probe claudeKeychainProbe) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, claudeCredentialsName))
	return (err == nil && info.Mode().IsRegular()) || (probe != nil && probe(dir, isDefault))
}

// defaultClaudeAccountLabel turns ~/.claude-work into "Claude Work".
func defaultClaudeAccountLabel(dir string) string {
	base := strings.TrimPrefix(filepath.Base(dir), ".")
	base = strings.TrimPrefix(base, "claude-")
	base = strings.TrimPrefix(base, "claude")
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.TrimSpace(base)
	if base == "" {
		return filepath.Base(dir)
	}
	return "Claude " + strings.ToUpper(base[:1]) + base[1:]
}
