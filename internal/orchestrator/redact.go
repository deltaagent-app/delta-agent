package orchestrator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// Secret and connection values never go into the context, timeline or API,
// but an agent can still print one: `echo $STRIPE_KEY`, a curl -v, a config
// dump. Whatever Delta Agent stores from a task or sends out (messages, artifact
// HTML, issues and their comments, memories, check output, webhook payloads,
// tracker pushes) would then carry it into the conversation, search, exports
// and other services. The masker replaces exact occurrences of the project's
// opened values, and text shaped like a well-known credential (redact_shapes.go),
// before the text is stored or sent. Values are only held in memory for one
// batch and are never logged.

// minMaskedValue skips values too short to mask without rewriting ordinary
// text ("1", "on", "dev").
const minMaskedValue = 4

// secretMasker replaces known values with a label naming where they came from,
// then credential shapes with a label naming their kind. A nil masker, or one
// without values, still masks the shapes.
type secretMasker struct {
	r *strings.Replacer
}

type maskedValue struct{ value, label string }

// Mask returns s with every known value and credential shape replaced.
func (m *secretMasker) Mask(s string) string {
	if s == "" {
		return s
	}
	if m != nil && m.r != nil {
		s = m.r.Replace(s)
	}
	return maskTokenShapes(s)
}

// HasValues reports whether the masker knows any stored value; without one it
// masks credential shapes only.
func (m *secretMasker) HasValues() bool { return m != nil && m.r != nil }

// MaskMessages masks the content of each message in place, and the values
// of its status line's Msg.
func (m *secretMasker) MaskMessages(msgs []model.Message) {
	for i := range msgs {
		msgs[i].Content = m.Mask(msgs[i].Content)
		msgs[i].ContentMsg = m.maskMsg(msgs[i].ContentMsg)
	}
}

// MaskJSON masks every string inside a JSON document (keys stay), for stored
// payloads such as webhook bodies and timeline rows. It returns raw unchanged
// when nothing needed masking or raw is not JSON, so an untouched row keeps
// its exact bytes.
func (m *secretMasker) MaskJSON(raw string) string {
	if raw == "" {
		return raw
	}
	// Cheap test first: masking the encoded text finds every value an
	// escaped string could hold, because the replacer knows the JSON-escaped
	// form of each value.
	if m.Mask(raw) == raw {
		return raw
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	changed := false
	v = maskJSONValue(m, v, &changed)
	if !changed {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return string(out)
}

func maskJSONValue(m *secretMasker, v any, changed *bool) any {
	switch t := v.(type) {
	case string:
		if masked := m.Mask(t); masked != t {
			*changed = true
			return masked
		}
		return t
	case []any:
		for i := range t {
			t[i] = maskJSONValue(m, t[i], changed)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = maskJSONValue(m, t[k], changed)
		}
		return t
	}
	return v
}

func newSecretMasker(vals []maskedValue) *secretMasker {
	seen := map[string]bool{}
	var keep []maskedValue
	add := func(v, label string) {
		if len(v) < minMaskedValue || seen[v] {
			return
		}
		seen[v] = true
		keep = append(keep, maskedValue{v, label})
	}
	for _, v := range vals {
		// A value pasted with a trailing newline is printed without it.
		for _, form := range []string{v.value, strings.TrimSpace(v.value)} {
			add(form, v.label)
			// Jira Cloud credentials are stored as email:API_TOKEN. Also
			// mask the token alone and the encoded Basic auth header.
			if email, token, ok := strings.Cut(form, ":"); ok && strings.Contains(email, "@") && !strings.ContainsAny(form, " \t\n\r") {
				add(token, v.label)
				add(base64.StdEncoding.EncodeToString([]byte(form)), v.label)
			}
			// The same value inside HTML (an artifact) or a JSON string (a
			// tool payload, a webhook body) is written escaped.
			add(html.EscapeString(form), v.label)
			add(jsonEscaped(form), v.label)
		}
	}
	if len(keep) == 0 {
		return nil
	}
	// strings.Replacer tries patterns in argument order at each position:
	// longest first, so a value containing another is masked whole.
	sort.SliceStable(keep, func(i, j int) bool { return len(keep[i].value) > len(keep[j].value) })
	pairs := make([]string, 0, 2*len(keep))
	for _, v := range keep {
		pairs = append(pairs, v.value, v.label)
	}
	return &secretMasker{r: strings.NewReplacer(pairs...)}
}

// jsonEscaped is s as it appears between the quotes of a JSON string.
func jsonEscaped(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

// maskerFor opens the values a task's agent could have seen: every secret
// of its project, every shared secret that reaches it, and the env and header
// values of the connections loaded into its project. A value that cannot be
// opened is skipped; failures are logged without values, and masking what
// could be opened still applies.
func (o *Orchestrator) maskerFor(ctx context.Context, projectID string) *secretMasker {
	projectID = strings.TrimSpace(projectID)
	var vals []maskedValue
	rows, err := o.reachingSecrets(ctx, projectID)
	if err != nil {
		o.log.Warn("mask secrets: list", "project", projectID, "err", err)
	} else if len(rows) > 0 {
		box, err := o.sealer()
		if err != nil {
			o.log.Warn("mask secrets: key", "err", err)
		} else {
			for _, r := range rows {
				v, err := box.Open(r.SealedValue)
				if err != nil {
					continue
				}
				vals = append(vals, maskedValue{v, "[secret " + r.Name + "]"})
			}
		}
	}
	conns, err := o.projectConnections(ctx, projectID)
	if err != nil {
		o.log.Warn("mask secrets: connections", "project", projectID, "err", err)
	}
	for _, c := range conns {
		vals = append(vals, connectionMasked(c)...)
	}
	// Every task's agent may run on an account Delta Agent signs in, and its
	// credential is in the agent's environment.
	vals = append(vals, o.heldLoginValues(ctx)...)
	return newSecretMasker(vals)
}

// connectionMasked are the credential values of an opened connection.
func connectionMasked(c model.Connection) (vals []maskedValue) {
	label := "[connection " + c.Name + "]"
	for _, v := range c.Env {
		vals = append(vals, maskedValue{v, label})
	}
	for _, v := range c.Headers {
		vals = append(vals, maskedValue{v, label})
		// "Bearer <token>": the token alone is what an agent prints.
		if _, tok, ok := strings.Cut(v, " "); ok {
			vals = append(vals, maskedValue{strings.TrimSpace(tok), label})
		}
	}
	return vals
}

// minRefusedValue is the shortest connection value that maskerForAll knows: a
// variable such as LOG_LEVEL holds words that belong in a command as well.
const minRefusedValue = 8

// maskerForAll knows the values of every project, for a text that is about no
// single one. It fails closed: ErrSecretsLocked while the key is locked, even
// when nothing is stored yet, since its callers store a value next.
func (o *Orchestrator) maskerForAll(ctx context.Context) (*secretMasker, error) {
	box, err := o.sealer()
	if err != nil {
		return nil, fmt.Errorf("open the secrets key: %w", err)
	}
	rows, err := o.st.AllSecrets(ctx)
	if err != nil {
		return nil, err
	}
	var vals []maskedValue
	for _, r := range rows {
		if v, err := box.Open(r.SealedValue); err == nil {
			vals = append(vals, maskedValue{v, "[secret]"})
		}
	}
	conns, err := o.loadConnections(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range conns {
		for _, v := range connectionMasked(c) {
			if len(v.value) >= minRefusedValue {
				vals = append(vals, v)
			}
		}
	}
	return newSecretMasker(append(vals, o.heldLoginValues(ctx)...)), nil
}

// maskerForWrite is maskerFor for a write that must not store a value
// unmasked: while the secrets key is locked and the project holds sealed
// values it refuses with ErrSecretsLocked, as the tailer waits. Only a run
// token meets this in practice: a request with the operator token opens the
// key before its handler runs.
func (o *Orchestrator) maskerForWrite(ctx context.Context, projectID string) (*secretMasker, error) {
	if o.maskBlocked(ctx, projectID) {
		return nil, fmt.Errorf("%w: text cannot be masked before it opens; try again once the operator token or an admin's sign-in opens the key", ErrSecretsLocked)
	}
	return o.maskerFor(ctx, projectID), nil
}

// maskerForTask is maskerFor for the project of a task. A task that cannot be
// read gets the masker of unfiled tasks, which still masks the connections
// shared with every project and credential shapes.
func (o *Orchestrator) maskerForTask(ctx context.Context, taskID string) *secretMasker {
	projectID := ""
	if taskID != "" {
		if t, err := o.st.GetTask(ctx, taskID); err == nil && t != nil {
			projectID = t.ProjectID
		}
	}
	return o.maskerFor(ctx, projectID)
}
