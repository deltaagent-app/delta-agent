package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Connections in Agent mode: an agent proposes a new one or a change on a
// sensitive card. A connection runs a command on the machine of a task, or
// sends data to an address, so the card shows that command or address in full
// and which projects get it. The agent only names the variables or headers that
// need a value; the person types those (see thread_secret_actions.go for the
// way a typed value goes).

const saveConnectionName = "save_connection"

// secretFlagRE is a command-line flag whose next argument is a credential.
var secretFlagRE = regexp.MustCompile(`(?i)^--?[a-z0-9_.-]*(token|secret|password|passwd|api[_-]?key|access[_-]?key)$`)

// inlineCredentialRE is a credential inside a command, an argument or an
// address, with what names it in the first group: --token=x, API_KEY=x,
// ?api_key=x, "X-Api-Key: x", "Authorization: Bearer x" or --token x. One that
// starts with $ is a variable and holds nothing.
var inlineCredentialRE = regexp.MustCompile(`(?i)((?:token|secret|password|passwd|api[_-]?key|access[_-]?key)(?:=|:\s*)["']?|authorization[:=]\s*(?:bearer|basic|token)\s+|(?:^|\s)--?[a-z0-9_.-]*(?:token|secret|password|passwd|api[_-]?key|access[_-]?key)\s+)([^\s&"'$-][^\s&"']*)`)

// shownCredentialFree is a command, argument or address as a card shows it.
func shownCredentialFree(mask *secretMasker, text string) string {
	return inlineCredentialRE.ReplaceAllString(mask.Mask(text), "${1}[token]")
}

// noCredentialIn is noValueIn for a field that is run or called.
func noCredentialIn(mask *secretMasker, field, text string) error {
	if err := noValueIn(mask, field, text); err != nil {
		return err
	}
	if inlineCredentialRE.MatchString(text) {
		return fmt.Errorf("%w: %s holds a credential; name a variable or header in values instead and the person types it on the card", ErrInvalid, field)
	}
	return nil
}

// connectionShown is a connection as its card shows it. What a person once put
// into a command or an address as a credential is masked.
type connectionShown struct {
	Name             string        `json:"name"`
	Description      string        `json:"description"`
	Kind             string        `json:"kind"`
	Transport        string        `json:"transport,omitempty"`
	Command          string        `json:"command,omitempty"`
	Args             []string      `json:"args,omitempty"`
	URL              string        `json:"url,omitempty"`
	Enabled          bool          `json:"enabled"`
	AutoApproveTools bool          `json:"auto_approve_tools"`
	Scope            string        `json:"scope"`
	Projects         []cardProject `json:"projects,omitempty"`
}

// connectionAsked is what save_connection stores and its card shows.
type connectionAsked struct {
	// ConnectionID is the connection it changes, "" for a new one, and Version
	// its last update when this was proposed.
	ConnectionID string           `json:"connection_id,omitempty"`
	Version      int64            `json:"version,omitempty"`
	From         *connectionShown `json:"from,omitempty"`
	To           connectionShown  `json:"to"`
	// Values are the names of the variables or headers the person types a value
	// for. Kept keep the stored one and Removed lose it.
	Values  []string `json:"values"`
	Kept    []string `json:"kept"`
	Removed []string `json:"removed"`
	// Redirected: the kept values go to another command or address than before.
	Redirected bool `json:"redirected,omitempty"`
	// OffIn are the projects it reaches that switched it off for themselves.
	OffIn []cardProject `json:"off_in,omitempty"`
	// Reason is the agent's own.
	Reason string `json:"reason"`
}

// connectionEdit is what is asked for, by the agent's arguments or by the card.
type connectionEdit struct {
	id              string
	in              ConnectionInput
	values, removed []string
	reason          string
}

// edit is the change a stored card stands for: the fields that differ, so that
// what the card shows masked is never written back.
func (a connectionAsked) edit() connectionEdit {
	e := connectionEdit{id: a.ConnectionID, values: a.Values, removed: a.Removed, reason: a.Reason}
	to, created := a.To, a.From == nil
	from := connectionShown{}
	if !created {
		from = *a.From
	}
	text := func(had, has string) *string {
		if !created && had == has {
			return nil
		}
		return &has
	}
	e.in = ConnectionInput{Name: text(from.Name, to.Name), Description: text(from.Description, to.Description), Kind: text(from.Kind, to.Kind),
		Transport: text(from.Transport, to.Transport), Command: text(from.Command, to.Command), URL: text(from.URL, to.URL)}
	if created || !slices.Equal(from.Args, to.Args) {
		args := append([]string{}, to.Args...)
		e.in.Args = &args
	}
	if created || from.Enabled != to.Enabled {
		e.in.Enabled = &to.Enabled
	}
	if created || from.AutoApproveTools != to.AutoApproveTools {
		e.in.AutoApproveTools = &to.AutoApproveTools
	}
	e.in.Scope, e.in.Projects = shareEdit(created, from.Scope, to.Scope, from.Projects, to.Projects)
	return e
}

// connectionEditOf reads the model's arguments.
func (o *Orchestrator) connectionEditOf(ctx context.Context, p *actionPerson, mask *secretMasker, input json.RawMessage) (connectionEdit, error) {
	var in struct {
		ConnectionID     string    `json:"connection_id"`
		Name             *string   `json:"name"`
		Description      *string   `json:"description"`
		Kind             *string   `json:"kind"`
		Transport        *string   `json:"transport"`
		Command          *string   `json:"command"`
		Args             *[]string `json:"args"`
		URL              *string   `json:"url"`
		Values           []string  `json:"values"`
		RemoveValues     []string  `json:"remove_values"`
		Enabled          *bool     `json:"enabled"`
		AutoApproveTools *bool     `json:"auto_approve_tools"`
		Scope            *string   `json:"scope"`
		Projects         *[]string `json:"projects"`
		Reason           string    `json:"reason"`
	}
	if err := decodeAction(input, &in); err != nil {
		return connectionEdit{}, err
	}
	e := connectionEdit{id: strings.TrimSpace(in.ConnectionID), values: in.Values, removed: in.RemoveValues,
		in: ConnectionInput{Name: in.Name, Description: in.Description, Kind: in.Kind, Transport: in.Transport, Command: in.Command,
			Args: in.Args, URL: in.URL, Enabled: in.Enabled, AutoApproveTools: in.AutoApproveTools, Scope: in.Scope, Projects: in.Projects}}
	var err error
	if e.reason, err = proposalReason(mask, in.Reason); err != nil {
		return e, err
	}
	texts := map[string]*string{"name": in.Name, "description": in.Description, "command": in.Command, "url": in.URL}
	for _, field := range []string{"name", "description", "command", "url"} {
		if text := texts[field]; text != nil {
			check := noValueIn
			if field == "command" || field == "url" {
				check = noCredentialIn
			}
			if err := check(mask, field, *text); err != nil {
				return e, err
			}
		}
	}
	if in.URL != nil {
		if u, err := url.Parse(strings.TrimSpace(*in.URL)); err == nil && u.User != nil {
			return e, fmt.Errorf("%w: url holds a sign-in; name a header in values and the person types it on the card", ErrInvalid)
		}
	}
	if in.Args != nil {
		args := *in.Args
		// Joined too: a value can be spread over arguments.
		if err := noValueIn(mask, "args", strings.Join(args, " ")); err != nil {
			return e, err
		}
		for i, arg := range args {
			if err := noCredentialIn(mask, "args", arg); err != nil {
				return e, err
			}
			if i > 0 && secretFlagRE.MatchString(args[i-1]) && !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "$") {
				return e, fmt.Errorf("%w: args give a value for %s; name a variable in values instead and the person types it on the card", ErrInvalid, truncate(args[i-1], 80))
			}
		}
	}
	for _, name := range append(slices.Clone(in.Values), in.RemoveValues...) {
		if err := noValueIn(mask, "values", name); err != nil {
			return e, err
		}
		if strings.ContainsAny(name, "=: ") {
			return e, fmt.Errorf("%w: values are names only, such as API_TOKEN; the person types each value on the card", ErrInvalid)
		}
	}
	var had []string
	if e.id != "" {
		c, err := o.GetConnection(ctx, e.id)
		if err != nil {
			return e, err
		}
		had = c.Projects
	}
	return e, p.newlyNamed(ctx, o, had, in.Projects)
}

// sortedNames trims names and drops empty and repeated ones.
func sortedNames(in []string) []string {
	out := dedupeProjects(in)
	slices.Sort(out)
	return out
}

func (o *Orchestrator) showConnection(ctx context.Context, mask *secretMasker, c model.Connection) (connectionShown, error) {
	out := connectionShown{Name: c.Name, Description: mask.Mask(c.Description), Kind: string(c.Kind), Transport: c.Transport,
		Command: shownCredentialFree(mask, c.Command), URL: shownCredentialFree(mask, c.URL), Enabled: c.Enabled, AutoApproveTools: c.AutoApproveTools, Scope: string(c.Scope)}
	for i, arg := range c.Args {
		shown := shownCredentialFree(mask, arg)
		if i > 0 && secretFlagRE.MatchString(c.Args[i-1]) && !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "$") {
			shown = "[token]"
		}
		out.Args = append(out.Args, shown)
	}
	if c.Scope != model.ShareProjects {
		return out, nil
	}
	var err error
	out.Projects, err = o.cardProjects(ctx, c.Projects)
	return out, err
}

// connectionCard checks an edit against the connection as it is and says what
// it comes to, with the input that writes it. It changes nothing.
func (o *Orchestrator) connectionCard(ctx context.Context, p *actionPerson, mask *secretMasker, e connectionEdit) (connectionAsked, ConnectionInput, error) {
	out := connectionAsked{ConnectionID: e.id, Reason: e.reason}
	in := e.in
	fail := func(err error) (connectionAsked, ConnectionInput, error) { return out, in, err }
	d := connectionDraft{conn: model.Connection{Enabled: true, Scope: model.ShareAll}, env: map[string]string{}, headers: map[string]string{}}
	var before model.Connection
	if e.id != "" {
		c, err := o.GetConnection(ctx, e.id)
		if err != nil {
			return fail(err)
		}
		if c.Unreadable {
			return fail(conflict("the stored values of %s cannot be read, so it can only be changed on the Connections screen", c.Name))
		}
		before = *c
		from, err := o.showConnection(ctx, mask, before)
		if err != nil {
			return fail(err)
		}
		out.From, out.Version = &from, c.UpdatedAt.UnixMilli()
		d = connectionDraft{conn: before, env: before.Env, headers: before.Headers}
	}
	// Once without values, to know whether it takes variables or headers.
	trial := d
	if err := applyConnectionInput(&trial, in); err != nil {
		return fail(err)
	}
	values := map[string]*string{}
	hadValues := sortedNames(append(slices.Clone(before.EnvKeys), before.HeaderKeys...))
	for _, name := range sortedNames(e.removed) {
		if !slices.Contains(hadValues, name) {
			return fail(fmt.Errorf("%w: %s has no value to remove; it has %s", ErrInvalid, truncate(name, 80), branchList(hadValues)))
		}
		values[name] = nil
	}
	out.Values = sortedNames(e.values)
	for _, name := range out.Values {
		if _, both := values[name]; both {
			return fail(fmt.Errorf("%w: %s is both in values and in remove_values", ErrInvalid, truncate(name, 80)))
		}
		value := "x"
		if p.accepting {
			value = p.typed[name]
		}
		values[name] = &value
	}
	if len(values) > 0 {
		if c := trial.conn; c.Kind == model.ConnectionMCP && c.Transport != model.TransportStdio {
			in.Headers = values
		} else {
			in.Env = values
		}
	}
	if err := applyConnectionInput(&d, in); err != nil {
		return fail(err)
	}
	if err := validateConnection(d); err != nil {
		return fail(err)
	}
	scope, projects, err := o.applyShare(ctx, d.conn.Scope, d.conn.Projects, in.Scope, in.Projects)
	if err != nil {
		return fail(err)
	}
	if scope != d.conn.Scope || !sameProjects(projects, d.conn.Projects) {
		d.conn.Scope, d.conn.Projects = scope, projects
	}
	if err := o.checkAPIEnvClash(ctx, d); err != nil {
		return fail(err)
	}
	all, err := o.st.ListConnections(ctx)
	if err != nil {
		return fail(err)
	}
	for _, other := range all {
		if other.Name == d.conn.Name && other.ID != e.id {
			return fail(takenName(duplicateConnection(store.ErrDuplicate, d.conn.Name)))
		}
	}
	has := append(sortedKeys(d.env), sortedKeys(d.headers)...)
	out.Kept, out.Removed = []string{}, []string{}
	for _, name := range hadValues {
		switch {
		case !slices.Contains(has, name):
			out.Removed = append(out.Removed, name)
		case !slices.Contains(out.Values, name):
			out.Kept = append(out.Kept, name)
		}
	}
	if out.To, err = o.showConnection(ctx, mask, d.conn); err != nil {
		return fail(err)
	}
	was, is := before, d.conn
	out.Redirected = len(out.Kept) > 0 && (was.Command != is.Command || !slices.Equal(was.Args, is.Args) || was.URL != is.URL || was.Transport != is.Transport)
	var off []string
	for _, id := range before.DisabledProjects {
		if d.conn.Scope.Reaches(d.conn.Projects, id) {
			off = append(off, id)
		}
	}
	if len(off) > 0 {
		out.OffIn, err = o.cardProjects(ctx, off)
	}
	return out, in, err
}

func planSaveConnection(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	mask, err := o.maskerForAll(ctx) // refuses while the key is locked
	if err != nil {
		return actionPlan{}, err
	}
	var e connectionEdit
	var version int64
	if p.accepting {
		var card connectionAsked
		if err := decodeAction(input, &card); err != nil {
			return actionPlan{}, err
		}
		e, version = card.edit(), card.Version
	} else if e, err = o.connectionEditOf(ctx, p, mask, input); err != nil {
		return actionPlan{}, err
	}
	asked, in, err := o.connectionCard(ctx, p, mask, e)
	if err != nil {
		return actionPlan{}, err
	}
	if p.accepting && asked.Version != version {
		return actionPlan{}, cardMoved("the connection " + asked.From.Name)
	}
	plan := actionPlan{title: asked.To.Name, input: asked}
	if asked.From != nil && len(asked.Values)+len(asked.Removed) == 0 && reflect.DeepEqual(*asked.From, asked.To) {
		plan.nothing = "The connection is like that already. Nothing was proposed. Name a variable or header in values to have the person type another value."
		return plan, nil
	}
	plan.same = func(act model.AgentAction, _ bool) bool {
		var other connectionAsked
		if act.State == model.ActionDone || json.Unmarshal(act.Input, &other) != nil {
			return false
		}
		other.Reason = asked.Reason
		return reflect.DeepEqual(other, asked)
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		by := store.AcceptedAction{Owner: p.owner, Thread: p.thread, ID: id}
		var err error
		if asked.ConnectionID == "" {
			_, err = o.createConnection(ctx, in, "", by)
		} else {
			_, err = o.updateConnection(ctx, asked.ConnectionID, in, asked.Version, by)
		}
		return "", takenName(err)
	}
	return plan, nil
}

var saveConnectionAction = agentAction{
	name: saveConnectionName,
	area: areaAccess,
	description: "Proposes a new connection, or with connection_id a change of one: an MCP server that agents load, or an HTTP API whose credentials are set in their shell. " +
		"It never happens by itself, at any autonomy level: an admin accepts the card in their own signed-in session. The card shows the exact command or address and which projects get it. " +
		"Never give a credential, in no field: name the variables or headers in values and the person types each value on the card. Prefer the Connections screen for a service in its catalogue.",
	input: toolInput([]string{"reason"}, map[string]any{
		"connection_id":      toolText("The connection to change, from list_connections. Left out, a new one."),
		"name":               toolText("Lowercase letters, digits, - and _. Required for a new one."),
		"description":        toolText("What agents use it for."),
		"kind":               toolEnum("Required for a new one.", string(model.ConnectionMCP), string(model.ConnectionAPI)),
		"transport":          toolEnum("For mcp: stdio runs a command, http and sse call a url.", model.TransportStdio, model.TransportHTTP, model.TransportSSE),
		"command":            toolText("For stdio: the program."),
		"args":               toolTexts("For stdio: its arguments, one per item, all of them."),
		"url":                toolText("For http, sse and api: the address, without credentials."),
		"values":             toolTexts("Names of the variables (stdio, api) or headers (http, sse) the person types a value for. Names only."),
		"remove_values":      toolTexts("Names whose stored value goes away."),
		"enabled":            map[string]any{"type": "boolean", "description": "Whether tasks load it. On for a new one."},
		"auto_approve_tools": map[string]any{"type": "boolean", "description": "For mcp: agents call its tools without asking the person."},
		"scope":              toolEnum("Which projects get it. All for a new one when left out.", string(model.ShareAll), string(model.ShareProjects)),
		"projects":           toolTexts("With scope projects: the ids of the projects, all of them, not only new ones."),
		"reason":             toolText("Why you propose this, in one or two sentences."),
	}),
	plan:     planSaveConnection,
	made:     notMadeYet,
	repeats:  true,
	instance: true,
	sensitive: &sensitiveAction{
		allowed: func(r SourceReader) bool { return r.Administers },
		refused: errAdminSecrets,
		typed: func(input json.RawMessage) []string {
			var asked connectionAsked
			if json.Unmarshal(input, &asked) != nil {
				return nil
			}
			return asked.Values
		},
		log: func(input json.RawMessage) map[string]any {
			var asked connectionAsked
			if json.Unmarshal(input, &asked) != nil {
				return nil
			}
			out := map[string]any{"name": asked.To.Name, "new": asked.ConnectionID == "", "kind": asked.To.Kind, "values": asked.Values}
			for field, text := range map[string]string{"command": strings.Join(append([]string{asked.To.Command}, asked.To.Args...), " "), "url": asked.To.URL} {
				if text != "" {
					out[field] = truncate(text, 500)
				}
			}
			sharedLog(out, asked.To.Scope, asked.To.Projects)
			return out
		},
	},
}
