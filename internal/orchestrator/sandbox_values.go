package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The hosts and limits of a run in the sandbox. They come from three places:
// the server's configuration, the project and the task. Hosts add up; of each
// limit the most specific one counts, up to the server's maximum. They are
// combined when a run starts, so a change holds for the next run without a
// restart, and a run that is going keeps its recipe.
//
// A person sets the project's (an admin) and the task's. An agent only takes
// away from what the work it starts would get (model.TaskSandbox.OnlyHosts,
// MaxCPUs, MaxMemory), and that work never gets more than the agent's own task
// has (taskSandbox). The same holds for work that is there already: it does not
// instruct, edit or retry a task that reaches more (authorizeSandboxReach),
// and one held below its project sets up no schedule or trigger, whose tasks
// would run with the project's (authorizeSandboxAutomation).

// maxSandboxHosts bounds one list of hosts.
const maxSandboxHosts = 200

// minSandboxMemory is the least memory a limit can leave: an agent's own
// program does not start with less.
const minSandboxMemory = "256M"

// SandboxInput is what a request changes about a task's sandbox. Absent
// fields keep what the task has or takes over from the task it follows.
type SandboxInput struct {
	// Hosts are added to the project's. An agent can only name hosts its own
	// task reaches.
	Hosts *[]string `json:"hosts"`
	// OnlyHosts leaves no more than these of all the hosts.
	OnlyHosts *[]string `json:"only_hosts"`
	// AllHosts takes OnlyHosts off the task, which then follows its project
	// again. Only a person can. An empty OnlyHosts is something else: no hosts.
	AllHosts bool `json:"all_hosts,omitempty"`
	// CPUs and Memory take the place of the project's limits, "" goes back to
	// them. An agent can only lower them.
	CPUs   *string `json:"cpus"`
	Memory *string `json:"memory"`
}

// SandboxProjectInput is the PUT /api/projects/{id}/sandbox payload. Absent
// fields keep their value. Enabled is refused: the switch is a move, which an
// admin sees before it is made (MoveProjectSandbox).
type SandboxProjectInput struct {
	Enabled *bool     `json:"enabled"`
	Hosts   *[]string `json:"hosts"`
	CPUs    *string   `json:"cpus"`
	Memory  *string   `json:"memory"`
	Network *string   `json:"network"`
}

// sandboxValues are the combined hosts and limits of a run.
type sandboxValues struct {
	Hosts   []string
	Limits  model.SandboxLimits
	Network string
	From    *model.SandboxFrom
}

// sandboxMaximum are the highest limits anyone can set.
func sandboxMaximum(cfg *config.Config) model.SandboxMaximum {
	server := sandboxLimits(cfg)
	out := model.SandboxMaximum{CPUs: cfg.Container.MaxCPUs, Memory: cfg.Container.MaxMemory}
	if out.CPUs == "" {
		out.CPUs = server.CPUs
	}
	if out.Memory == "" {
		out.Memory = server.MemoryMax
	}
	return out
}

// combineSandbox puts the three levels together.
func combineSandbox(cfg *config.Config, project model.SandboxSettings, task *model.TaskSandbox) sandboxValues {
	task = task.Clone()
	server, maximum := sandboxLimits(cfg), sandboxMaximum(cfg)
	out := sandboxValues{Hosts: []string{}, Network: project.Network, From: &model.SandboxFrom{}}
	from := map[string]string{}
	for _, level := range []struct {
		name  string
		hosts []string
	}{
		{model.SandboxFromServer, cfg.Container.Allow},
		{model.SandboxFromProject, project.Hosts},
		{model.SandboxFromTask, task.Hosts},
	} {
		for _, h := range level.hosts {
			if from[h] == "" {
				from[h] = level.name
				out.Hosts = append(out.Hosts, h)
			}
		}
	}
	if task.OnlyHosts != nil {
		all := out.Hosts
		out.Hosts = []string{}
		kept := map[string]string{}
		for _, h := range *task.OnlyHosts {
			if by := coveringHost(all, h); by != "" && kept[h] == "" {
				kept[h] = from[by]
				out.Hosts = append(out.Hosts, h)
			}
		}
		// A network past the gateway would reach them all.
		from, out.Network = kept, ""
	}
	if len(from) > 0 {
		out.From.Hosts = from
	}

	limit := func(server, project, task, maximum, held string, least func(a, b string) string) (string, string) {
		value, level := server, model.SandboxFromServer
		if project != "" {
			value, level = project, model.SandboxFromProject
		}
		if task != "" {
			value, level = task, model.SandboxFromTask
		}
		if cut := least(value, maximum); cut != value {
			value, level = cut, model.SandboxFromMaximum
		}
		if cut := least(value, held); cut != value {
			value, level = cut, model.SandboxFromAgent
		}
		if value == "" {
			level = ""
		}
		return value, level
	}
	out.Limits.CPUs, out.From.CPUs = limit(server.CPUs, project.CPUs, task.CPUs, maximum.CPUs, task.MaxCPUs, config.MinCPUs)
	out.Limits.MemoryMax, out.From.Memory = limit(server.MemoryMax, project.Memory, task.Memory, maximum.Memory, task.MaxMemory, config.MinSize)
	if out.Limits.MemoryMax != "" {
		out.Limits.MemoryHigh = scaledHigh(server, out.Limits.MemoryMax)
		out.Limits.SwapMax = server.SwapMax
	}
	return out
}

// scaledHigh is where a run with memory max is held back: as far below it as
// the server's own is below the server's limit.
func scaledHigh(server model.SandboxLimits, max string) string {
	if max == server.MemoryMax {
		return server.MemoryHigh
	}
	top, okTop := config.SizeBytes(server.MemoryMax)
	high, okHigh := config.SizeBytes(server.MemoryHigh)
	n, ok := config.SizeBytes(max)
	if !okTop || !okHigh || !ok || top == 0 || high == 0 || high > top {
		return ""
	}
	return strconv.FormatUint(uint64(float64(n)*(float64(high)/float64(top)))>>20, 10) + "M"
}

// coveringHost is the entry of hosts that opens all that host opens, "" for
// none.
func coveringHost(hosts []string, host string) string {
	want, err := egress.ParseRule(host)
	if err != nil {
		return ""
	}
	for _, h := range hosts {
		if r, err := egress.ParseRule(h); err == nil && r.Covers(want) {
			return h
		}
	}
	return ""
}

// uncovered is the first of hosts that within does not open, "" for none.
func uncovered(hosts, within []string) string {
	for _, h := range hosts {
		if coveringHost(within, h) == "" {
			return h
		}
	}
	return ""
}

// narrowHosts is what two lists of OnlyHosts leave together; nil is all.
func narrowHosts(a, b *[]string) *[]string {
	if a == nil || b == nil {
		if a == nil {
			a = b
		}
		if a == nil {
			return nil
		}
		out := append([]string{}, *a...)
		return &out
	}
	out := []string{}
	for _, pair := range [][2][]string{{*a, *b}, {*b, *a}} {
		for _, h := range pair[0] {
			if coveringHost(pair[1], h) != "" && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return &out
}

// normalizeSandboxHosts checks a list of hosts as [container] allow is
// checked, and writes each the same way.
func normalizeSandboxHosts(list []string) ([]string, error) {
	out := []string{}
	for _, entry := range list {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		rule, err := egress.ParseRule(entry)
		if err != nil {
			return nil, fmt.Errorf("%w: hosts: %v", ErrInvalid, err)
		}
		if s := rule.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) > maxSandboxHosts {
		return nil, fmt.Errorf("%w: a list takes at most %d hosts", ErrInvalid, maxSandboxHosts)
	}
	return out, nil
}

// normalizeSandboxCPUs and normalizeSandboxMemory check a limit somebody sets
// against the server's maximum. Empty follows the level above.
func normalizeSandboxCPUs(s string, maximum model.SandboxMaximum) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !config.ValidCPUs(s) || config.MinCPUs(s, "0.1") != "0.1" && s != "0.1" {
		return "", fmt.Errorf("%w: cpus %q is not a number of CPUs of at least 0.1, such as 2 or 1.5", ErrInvalid, s)
	}
	if config.MinCPUs(s, maximum.CPUs) != s {
		return "", fmt.Errorf("%w: cpus %s is above this server's maximum of %s", ErrInvalid, s, maximum.CPUs)
	}
	return s, nil
}

func normalizeSandboxMemory(s string, maximum model.SandboxMaximum) (string, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" {
		return "", nil
	}
	if _, ok := config.SizeBytes(s); !ok || config.MinSize(minSandboxMemory, s) != minSandboxMemory {
		return "", fmt.Errorf("%w: memory %q is not a size of at least %s, such as 4G or 512M", ErrInvalid, s, minSandboxMemory)
	}
	if config.MinSize(s, maximum.Memory) != s {
		return "", fmt.Errorf("%w: memory %s is above this server's maximum of %s", ErrInvalid, s, maximum.Memory)
	}
	return s, nil
}

// UpdateProjectSandbox changes a project's hosts, limits and network. Only a
// person does (the route is a human gate). It holds for new runs.
func (o *Orchestrator) UpdateProjectSandbox(ctx context.Context, id string, in SandboxProjectInput) (*model.Project, error) {
	if in.Enabled != nil {
		return nil, fmt.Errorf("%w: enabled cannot be set here: preview the move with GET /api/projects/{id}/sandbox/move and make it with POST", ErrInvalid)
	}
	// A move writes the hosts too.
	o.protectedBranches.Lock()
	defer o.protectedBranches.Unlock()
	p, err := o.st.GetProject(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	next, maximum := p.SandboxSettings, sandboxMaximum(o.conf())
	if in.Hosts != nil {
		if next.Hosts, err = normalizeSandboxHosts(*in.Hosts); err != nil {
			return nil, err
		}
	}
	if in.CPUs != nil {
		if next.CPUs, err = normalizeSandboxCPUs(*in.CPUs, maximum); err != nil {
			return nil, err
		}
	}
	if in.Memory != nil {
		if next.Memory, err = normalizeSandboxMemory(*in.Memory, maximum); err != nil {
			return nil, err
		}
	}
	if in.Network != nil {
		switch n := strings.TrimSpace(*in.Network); n {
		case "", model.SandboxDirect:
			next.Network = n
		default:
			return nil, fmt.Errorf("%w: network %q must be %q or empty", ErrInvalid, n, model.SandboxDirect)
		}
	}
	if in.Hosts != nil || in.CPUs != nil || in.Memory != nil || in.Network != nil {
		if err := o.st.SetProjectSandboxSettings(ctx, id, next); err != nil {
			return nil, err
		}
		o.log.Info("project sandbox settings changed", "project", id, "hosts", len(next.Hosts),
			"cpus", next.CPUs, "memory", next.Memory, "network", next.Network)
	}
	return o.GetProject(ctx, id)
}

// ProjectSandbox is a project's sandbox with what the server gives it.
func (o *Orchestrator) ProjectSandbox(ctx context.Context, id string) (*model.SandboxView, error) {
	p, err := o.st.GetProject(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	cfg := o.conf()
	show := func(v sandboxValues) model.SandboxSettings {
		return model.SandboxSettings{Hosts: v.Hosts, CPUs: v.Limits.CPUs, Memory: v.Limits.MemoryMax, Network: v.Network}
	}
	return &model.SandboxView{
		Enabled: p.Sandbox, State: p.SandboxState(), Exception: p.SandboxException, Settings: p.SandboxSettings, Maximum: sandboxMaximum(cfg),
		Server:    show(combineSandbox(cfg, model.SandboxSettings{}, nil)),
		Effective: show(combineSandbox(cfg, p.SandboxSettings, nil)),
	}, nil
}

// ownSandbox are the values of the task an agent caller runs in, or for an
// agent of Agent mode those of the project, and the task's own changes.
func (o *Orchestrator) ownSandbox(ctx context.Context, c Caller, project model.SandboxSettings) (sandboxValues, *model.TaskSandbox, error) {
	var own *model.TaskSandbox
	if !c.thread {
		if c.TaskID == "" {
			// An agent nobody knows hands on no more than nothing.
			own = &model.TaskSandbox{OnlyHosts: &[]string{}}
		} else {
			task, err := o.st.GetTask(ctx, c.TaskID)
			if err != nil {
				return sandboxValues{}, nil, err
			}
			if task == nil {
				return sandboxValues{}, nil, fmt.Errorf("%w: task %s", ErrNotFound, c.TaskID)
			}
			own = task.Sandbox
		}
	}
	return combineSandbox(o.conf(), project, own), own, nil
}

// taskSandbox resolves what a new or edited task changes about its project's
// sandbox: what in asks for, over what base has (the task it follows, or the
// task itself). For an agent caller the result gives no more than the agent's
// own task has: an explicit request for more is refused as a human gate, and
// what it takes over is held down.
func (o *Orchestrator) taskSandbox(ctx context.Context, c Caller, project *model.Project, base *model.TaskSandbox, in *SandboxInput) (*model.TaskSandbox, error) {
	if project == nil {
		if in != nil {
			return nil, fmt.Errorf("%w: a task without a project has no sandbox", ErrInvalid)
		}
		return nil, nil
	}
	if in != nil && !project.Sandbox {
		return nil, fmt.Errorf("%w: project %q does not run its tasks in the sandbox, so a task has no hosts or limits of its own there", ErrInvalid, project.Name)
	}
	if in == nil {
		in = &SandboxInput{}
	}
	if in.AllHosts {
		if in.OnlyHosts != nil {
			return nil, fmt.Errorf("%w: only_hosts and all_hosts exclude each other", ErrInvalid)
		}
		if c.Agent {
			return nil, humanGate("only the human gives a task all the hosts of its project again")
		}
	}
	if !project.Sandbox && base.IsZero() {
		// Nothing to hand on, unless the agent's own task was held down:
		// the switch can go on before the new task starts.
		if !c.Agent || c.thread || c.TaskID == "" {
			return nil, nil
		}
		if own, err := o.st.GetTask(ctx, c.TaskID); err != nil || own == nil || own.Sandbox.IsZero() {
			return nil, err
		}
	}
	cfg := o.conf()
	out := base.Clone()
	var hosts, only []string
	var err error
	if in.Hosts != nil {
		if hosts, err = normalizeSandboxHosts(*in.Hosts); err != nil {
			return nil, err
		}
	}
	if in.OnlyHosts != nil {
		if only, err = normalizeSandboxHosts(*in.OnlyHosts); err != nil {
			return nil, err
		}
	}
	// A limit beyond the server's maximum is refused whoever asks.
	maximum := sandboxMaximum(cfg)
	var cpus, memory string
	if in.CPUs != nil {
		if cpus, err = normalizeSandboxCPUs(*in.CPUs, maximum); err != nil {
			return nil, err
		}
	}
	if in.Memory != nil {
		if memory, err = normalizeSandboxMemory(*in.Memory, maximum); err != nil {
			return nil, err
		}
	}

	if !c.Agent {
		// What an agent held down was its own work; a person starts from
		// the project, and from what people gave the task before.
		if in.AllHosts {
			out.OnlyHosts = nil
		}
		if in.Hosts != nil {
			setTaskHosts(out, hosts, slices.Concat(cfg.Container.Allow, project.SandboxSettings.Hosts))
		}
		if in.OnlyHosts != nil {
			out.OnlyHosts = &only
		}
		if in.CPUs != nil {
			out.CPUs, out.MaxCPUs = cpus, ""
		}
		if in.Memory != nil {
			out.Memory, out.MaxMemory = memory, ""
		}
		return orNil(out), nil
	}

	own, ownTask, err := o.ownSandbox(ctx, c, project.SandboxSettings)
	if err != nil {
		return nil, err
	}
	if in.Hosts != nil {
		if h := uncovered(hosts, own.Hosts); h != "" {
			return nil, humanGate("an agent can give a task only hosts its own task reaches; %s is the human's decision", h)
		}
		out.Hosts = hosts
	}
	// What the task takes over from another one can hold hosts a person gave
	// that one only.
	out.Hosts = slices.DeleteFunc(out.Hosts, func(h string) bool { return coveringHost(own.Hosts, h) == "" })
	if in.OnlyHosts != nil {
		if h := uncovered(only, own.Hosts); h != "" {
			return nil, humanGate("an agent can give a task only hosts its own task reaches; %s is the human's decision", h)
		}
		out.OnlyHosts = narrowHosts(out.OnlyHosts, &only)
	}
	if ownTask != nil {
		out.OnlyHosts = narrowHosts(out.OnlyHosts, ownTask.OnlyHosts)
	}
	if cpus != "" {
		if config.MinCPUs(cpus, own.Limits.CPUs) != cpus {
			return nil, humanGate("an agent can only lower the limits of a task it starts; more than %s CPUs is the human's decision", own.Limits.CPUs)
		}
		out.MaxCPUs = config.MinCPUs(cpus, out.MaxCPUs)
	}
	if memory != "" {
		if config.MinSize(memory, own.Limits.MemoryMax) != memory {
			return nil, humanGate("an agent can only lower the limits of a task it starts; more than %s of memory is the human's decision", own.Limits.MemoryMax)
		}
		out.MaxMemory = config.MinSize(memory, out.MaxMemory)
	}
	// Held down only where it would get more: work that follows the project
	// keeps following it when a person changes that.
	got := combineSandbox(cfg, project.SandboxSettings, out)
	if config.MinCPUs(got.Limits.CPUs, own.Limits.CPUs) != got.Limits.CPUs {
		out.MaxCPUs = own.Limits.CPUs
	}
	if config.MinSize(got.Limits.MemoryMax, own.Limits.MemoryMax) != got.Limits.MemoryMax {
		out.MaxMemory = own.Limits.MemoryMax
	}
	if ownTask != nil {
		out.MaxCPUs = config.MinCPUs(out.MaxCPUs, ownTask.MaxCPUs)
		out.MaxMemory = config.MinSize(out.MaxMemory, ownTask.MaxMemory)
	}
	return orNil(out), nil
}

// setTaskHosts replaces the hosts a person gave a task. What the task is held
// down to stays, with these on top; a host taken off goes from there too,
// unless the levels above (listed) give it.
func setTaskHosts(t *model.TaskSandbox, hosts, listed []string) {
	gone := slices.DeleteFunc(slices.Clone(t.Hosts), func(h string) bool {
		return slices.Contains(hosts, h) || coveringHost(listed, h) != ""
	})
	t.Hosts = hosts
	if t.OnlyHosts != nil {
		*t.OnlyHosts = slices.DeleteFunc(*t.OnlyHosts, func(h string) bool { return slices.Contains(gone, h) })
	}
	openToTask(t, hosts)
}

// openToTask adds hosts to those a task is held down to, if it is.
func openToTask(t *model.TaskSandbox, hosts []string) {
	if t.OnlyHosts == nil {
		return
	}
	for _, h := range hosts {
		if coveringHost(*t.OnlyHosts, h) == "" {
			*t.OnlyHosts = append(*t.OnlyHosts, h)
		}
	}
}

func orNil(t *model.TaskSandbox) *model.TaskSandbox {
	if t.IsZero() {
		return nil
	}
	return t
}

// inheritedSandbox is what a new task takes over from the task it follows. A
// person's follow-up leaves out what an agent held down, and a task in another
// project takes over nothing: those values were given for that project.
func inheritedSandbox(c Caller, parent *model.Task, projectID string) *model.TaskSandbox {
	if parent == nil || parent.Sandbox == nil || parent.ProjectID != projectID {
		return nil
	}
	out := parent.Sandbox.Clone()
	if !c.Agent {
		out.OnlyHosts, out.MaxCPUs, out.MaxMemory = nil, "", ""
	}
	return out
}

// authorizeSandboxReach refuses an agent work on a task that reaches more than
// its own: what it writes there is carried out with hosts a person gave that
// task, or that somebody kept from the agent. run is the task's live run, nil
// for none.
func (o *Orchestrator) authorizeSandboxReach(ctx context.Context, c Caller, task model.Task, run *model.Run) error {
	if !c.Agent || task.ProjectID == "" {
		return nil
	}
	project, err := o.st.GetProject(ctx, task.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !project.Sandbox {
		return nil
	}
	own, _, err := o.ownSandbox(ctx, c, project.SandboxSettings)
	if err != nil {
		return err
	}
	theirs := combineSandbox(o.conf(), project.SandboxSettings, task.Sandbox)
	hosts, network := theirs.Hosts, theirs.Network
	if run != nil && run.Sandbox != nil {
		hosts, network = run.Sandbox.Hosts.List, run.Sandbox.Network
		// And what a person opened for it since it started.
		opened, err := o.openedHosts(ctx, run.ID)
		if err != nil {
			return err
		}
		hosts = slices.Clone(hosts)
		for _, h := range opened {
			rule, err := egress.ParseRule(net.JoinHostPort(h.Host, strconv.Itoa(h.Port)))
			if err != nil {
				return err
			}
			hosts = append(hosts, rule.String())
		}
	}
	if own.Network == model.SandboxDirect {
		return nil
	}
	if h := uncovered(hosts, own.Hosts); h != "" || network == model.SandboxDirect {
		return humanGate("task %s reaches hosts that this agent does not (%s); an agent cannot instruct, edit or retry it, so the human has to do that",
			task.ID, nonEmpty(h, "its network is direct"))
	}
	return nil
}

// authorizeSandboxAutomation refuses a schedule or trigger to an agent whose
// own task has less than its project gives: the tasks it starts would run with
// the project's.
func (o *Orchestrator) authorizeSandboxAutomation(ctx context.Context, c Caller, what string, project *model.Project) error {
	if !c.Agent || c.thread || project == nil || !project.Sandbox {
		return nil
	}
	own, _, err := o.ownSandbox(ctx, c, project.SandboxSettings)
	if err != nil {
		return err
	}
	all := combineSandbox(o.conf(), project.SandboxSettings, nil)
	if uncovered(all.Hosts, own.Hosts) == "" && all.Network == own.Network &&
		config.MinCPUs(all.Limits.CPUs, own.Limits.CPUs) == all.Limits.CPUs &&
		config.MinSize(all.Limits.MemoryMax, own.Limits.MemoryMax) == all.Limits.MemoryMax {
		return nil
	}
	return humanGate("the tasks of a %s run with the project's hosts and limits, which are more than this task has; only the human can set it up or change it", what)
}

// authorizeSandboxStart is authorizeSandboxAutomation for one that is there:
// running it, switching it on or taking over its secret starts the same tasks.
func (o *Orchestrator) authorizeSandboxStart(ctx context.Context, c Caller, what, projectID string) error {
	if !c.Agent || c.thread {
		return nil
	}
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return err
	}
	return o.authorizeSandboxAutomation(ctx, c, what, project)
}
