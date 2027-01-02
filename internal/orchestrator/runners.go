package orchestrator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Remote runners: machines that run agents for this server. This
// file holds the registry: creating a runner and its connect token, the views
// the API returns, and the errors a runner task can meet. runner_conn.go owns
// a connected runner's tunnel; runtime_router.go routes terminal calls to it.

// RunnerTokenPrefix marks a runner's connect token. It is never an operator
// or run token: the API accepts it on the connect endpoint only.
const RunnerTokenPrefix = "plr_"

// runnerTokenBytes is the random part of a runner token.
const runnerTokenBytes = 32

// maxRunnerName bounds a runner's name.
const maxRunnerName = 64

// IsRunnerToken reports whether a presented credential has the runner-token
// shape.
func IsRunnerToken(token string) bool { return strings.HasPrefix(token, RunnerTokenPrefix) }

// RunnerOfflineError reports a runner task whose runner is not connected:
// a start waits for it (the queue holds the task), and a call that needs the
// agent's terminal or files cannot be answered.
type RunnerOfflineError struct {
	RunnerID string
	Message  string
}

func (e *RunnerOfflineError) Error() string { return e.Message }
func (e *RunnerOfflineError) Unwrap() error { return ErrConflict }

// RunnerUnsupportedError reports a feature a runner task cannot use yet.
type RunnerUnsupportedError struct{ Message string }

func (e *RunnerUnsupportedError) Error() string { return e.Message }
func (e *RunnerUnsupportedError) Unwrap() error { return ErrConflict }

// runnerUnsupported refuses what a task on a runner cannot do yet.
func runnerUnsupported(what string) error {
	return &RunnerUnsupportedError{Message: what + " is not available for a task on a remote runner yet"}
}

func hashRunnerToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newRunnerToken() (string, error) {
	buf := make([]byte, runnerTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate runner token: %w", err)
	}
	return RunnerTokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// RunnerInput creates or changes a runner. A nil field keeps its value.
type RunnerInput struct {
	Name          *string `json:"name"`
	MaxConcurrent *int    `json:"max_concurrent"`
	// Labels replace the runner's labels: the words a pool asks for.
	Labels *[]string `json:"labels"`
	// OwnMachine marks a machine of the person whose Claude account is stored
	// here (model.Runner).
	OwnMachine *bool `json:"own_machine"`
}

func cleanRunnerName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: a runner needs a name", ErrInvalid)
	}
	if len(name) > maxRunnerName {
		return "", fmt.Errorf("%w: a runner name has at most %d characters", ErrInvalid, maxRunnerName)
	}
	return name, nil
}

func cleanRunnerLimit(n *int) (int, error) {
	if n == nil {
		return 0, nil
	}
	if *n < 0 || *n > 1000 {
		return 0, fmt.Errorf("%w: max_concurrent is 0 (the queue's limit) to 1000", ErrInvalid)
	}
	return *n, nil
}

// CreateRunner registers a runner and returns its connect token, which is
// never shown again.
func (o *Orchestrator) CreateRunner(ctx context.Context, in RunnerInput) (*model.RunnerToken, error) {
	if in.Name == nil {
		return nil, fmt.Errorf("%w: a runner needs a name", ErrInvalid)
	}
	name, err := cleanRunnerName(*in.Name)
	if err != nil {
		return nil, err
	}
	limit, err := cleanRunnerLimit(in.MaxConcurrent)
	if err != nil {
		return nil, err
	}
	var labels []string
	if in.Labels != nil {
		if labels, err = cleanRunnerLabels(*in.Labels); err != nil {
			return nil, err
		}
	}
	token, err := newRunnerToken()
	if err != nil {
		return nil, err
	}
	rec, err := o.st.CreateRunner(ctx, store.RunnerRecord{Name: name, TokenSHA256: hashRunnerToken(token), MaxConcurrent: limit, Labels: labels,
		OwnMachine: in.OwnMachine != nil && *in.OwnMachine})
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			return nil, &DuplicateNameError{Message: fmt.Sprintf("a runner named %q already exists", name)}
		}
		return nil, err
	}
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	view := o.runnerView(ctx, *rec, nil)
	return &model.RunnerToken{Runner: view, Token: token, Command: o.runnerCommand(name)}, nil
}

// runnerCommand is the command that starts a runner on its machine. The
// token goes in the environment, never in argv.
func (o *Orchestrator) runnerCommand(name string) string {
	url := strings.TrimSpace(o.conf().Notifications.PublicURL)
	if url == "" {
		url = o.platformBaseURL()
	}
	return fmt.Sprintf("DELTA_AGENT_RUNNER_TOKEN=<token> delta-agent runner --server %s --name %s",
		shellWord(url), shellWord(name))
}

// shellWord quotes s for a POSIX shell when it needs it.
func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@%+=,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ListRunners returns every runner with its live state.
func (o *Orchestrator) ListRunners(ctx context.Context) ([]model.Runner, error) {
	recs, err := o.st.ListRunners(ctx)
	if err != nil {
		return nil, err
	}
	counts := o.runnerTaskCounts(ctx)
	out := make([]model.Runner, 0, len(recs))
	for _, r := range recs {
		out = append(out, o.runnerView(ctx, r, counts))
	}
	return out, nil
}

// GetRunner returns one runner with its live state.
func (o *Orchestrator) GetRunner(ctx context.Context, id string) (*model.Runner, error) {
	rec, err := o.st.GetRunner(ctx, id)
	if err != nil {
		return nil, err
	}
	view := o.runnerView(ctx, *rec, o.runnerTaskCounts(ctx))
	return &view, nil
}

// UpdateRunner renames a runner or changes its queue limit or labels. A
// changed label moves no placed task: pooled tasks already on the runner
// stay, and the queue places new ones by the new labels.
func (o *Orchestrator) UpdateRunner(ctx context.Context, id string, in RunnerInput) (*model.Runner, error) {
	rec, err := o.st.GetRunner(ctx, id)
	if err != nil {
		return nil, err
	}
	name := rec.Name
	if in.Name != nil {
		if name, err = cleanRunnerName(*in.Name); err != nil {
			return nil, err
		}
	}
	limit := rec.MaxConcurrent
	if in.MaxConcurrent != nil {
		if limit, err = cleanRunnerLimit(in.MaxConcurrent); err != nil {
			return nil, err
		}
	}
	labels := rec.Labels
	if in.Labels != nil {
		if labels, err = cleanRunnerLabels(*in.Labels); err != nil {
			return nil, err
		}
	}
	own := rec.OwnMachine
	if in.OwnMachine != nil {
		own = *in.OwnMachine
	}
	rec, err = o.st.UpdateRunner(ctx, id, name, limit, labels, own)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			return nil, &DuplicateNameError{Message: fmt.Sprintf("a runner named %q already exists", name)}
		}
		return nil, err
	}
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	o.kickQueue()
	view := o.runnerView(ctx, *rec, o.runnerTaskCounts(ctx))
	return &view, nil
}

// RotateRunnerToken replaces a runner's token. The old one stops working at
// once and a runner connected with it is disconnected; its agents keep
// running and are picked up again when it connects with the new token.
func (o *Orchestrator) RotateRunnerToken(ctx context.Context, id string) (*model.RunnerToken, error) {
	rec, err := o.st.GetRunner(ctx, id)
	if err != nil {
		return nil, err
	}
	token, err := newRunnerToken()
	if err != nil {
		return nil, err
	}
	if err := o.st.SetRunnerToken(ctx, id, hashRunnerToken(token)); err != nil {
		return nil, err
	}
	o.disconnectRunner(id, "token replaced")
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	view := o.runnerView(ctx, *rec, o.runnerTaskCounts(ctx))
	return &model.RunnerToken{Runner: view, Token: token, Command: o.runnerCommand(rec.Name)}, nil
}

// DeleteRunner removes a runner that no live task runs on, disconnecting
// it. Projects that named it go back to this machine.
func (o *Orchestrator) DeleteRunner(ctx context.Context, id string) error {
	if err := o.st.DeleteRunner(ctx, id); err != nil {
		if errors.Is(err, store.ErrRunnerInUse) {
			return conflict("tasks that have not ended still run on this runner; stop or finish them first")
		}
		return err
	}
	if err := o.st.DeleteRunnerClaudeRunUsage(ctx, id); err != nil {
		o.log.Warn("remove the plan usage of a removed runner", "runner", id, "err", err)
	}
	o.disconnectRunner(id, "runner removed")
	o.forgetRunnerProbes(id)
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	return nil
}

// AuthenticateRunner resolves a presented connect token to its runner. ok is
// false for an unknown or malformed token.
func (o *Orchestrator) AuthenticateRunner(ctx context.Context, token string) (id string, ok bool, err error) {
	if !IsRunnerToken(token) || len(token) == len(RunnerTokenPrefix) {
		return "", false, nil
	}
	sum := hashRunnerToken(token)
	rec, err := o.st.RunnerByTokenHash(ctx, sum)
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if subtle.ConstantTimeCompare([]byte(rec.TokenSHA256), []byte(sum)) != 1 {
		return "", false, nil
	}
	return rec.ID, true, nil
}

// runnerTaskCounts counts each runner's tasks: those holding a queue slot
// and those that have not ended.
func (o *Orchestrator) runnerTaskCounts(ctx context.Context) map[string][2]int {
	out := make(map[string][2]int)
	if slots, err := o.st.CountSlotRunsByMachine(ctx); err == nil {
		for runner, byRepo := range slots {
			if runner == "" {
				continue
			}
			c := out[runner]
			for _, n := range byRepo {
				c[0] += n
			}
			out[runner] = c
		}
	}
	if live, err := o.st.CountLiveTasksByRunner(ctx); err == nil {
		for runner, n := range live {
			c := out[runner]
			c[1] = n
			out[runner] = c
		}
	}
	return out
}

func (o *Orchestrator) runnerView(ctx context.Context, rec store.RunnerRecord, counts map[string][2]int) model.Runner {
	v := model.Runner{
		ID:            rec.ID,
		Name:          rec.Name,
		MaxConcurrent: rec.MaxConcurrent,
		Labels:        rec.Labels,
		OwnMachine:    rec.OwnMachine,
		Hostname:      rec.Hostname,
		OS:            rec.OS,
		Version:       rec.Version,
		Backend:       rec.Backend,
		Agents:        rec.Agents,
		CreatedAt:     rec.CreatedAt,
		UpdatedAt:     rec.UpdatedAt,
	}
	if v.Agents == nil {
		v.Agents = []string{}
	}
	if v.Labels == nil {
		v.Labels = []string{}
	}
	if !rec.LastSeenAt.IsZero() {
		at := rec.LastSeenAt
		v.LastSeenAt = &at
	}
	if c, ok := counts[rec.ID]; ok {
		v.Active, v.Tasks = c[0], c[1]
	}
	if rc := o.runnerConn(rec.ID); rc != nil {
		v.Connected = true
		at := rc.connectedAt
		v.ConnectedAt = &at
		now := time.Now().UTC()
		v.LastSeenAt = &now
		// A connected runner is described by what it said on this
		// connection: the stored copy is written just after it registers.
		v.Hostname = rc.hello.Hostname
		v.OS = runnerOS(rc.hello)
		v.Version = rc.hello.Version
		v.Backend = rc.hello.Backend
		if rc.hello.Agents != nil {
			v.Agents = rc.hello.Agents
		}
		v.ServerURL = rc.hello.ServerURL
		v.Home = rc.hello.Home
		v.DataDir = rc.hello.DataDir
		if rc.hello.Version != "" && o.build.Version != "" && rc.hello.Version != o.build.Version {
			v.VersionMismatch = true
		}
		v.Sandbox = o.runnerSandboxView(rc)
	}
	return v
}

// taskRunnerName names a task's runner for messages, "" for this machine.
func (o *Orchestrator) runnerName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if rec, err := o.st.GetRunner(ctx, id); err == nil && rec != nil {
		return rec.Name
	}
	return id
}
