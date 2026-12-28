package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// IssueSeverity is a configuration check finding's severity.
type IssueSeverity string

const (
	SeverityError   IssueSeverity = "error"
	SeverityWarning IssueSeverity = "warning"
)

// Issue is one finding of Check: a key the schema does not know, a deprecated
// key in use, or a value that fails parsing or validation.
type Issue struct {
	Severity IssueSeverity `json:"severity"`
	Key      string        `json:"key"`
	Line     int           `json:"line"`
	Message  string        `json:"message"`
	Accepted string        `json:"accepted,omitempty"`
}

// CheckResult is the outcome of Check. OK is true when there is no error
// (warnings are allowed).
type CheckResult struct {
	Path   string  `json:"path"`
	Issues []Issue `json:"issues"`
	OK     bool    `json:"ok"`
}

// Check inspects the configuration file at path without changing it: a
// missing file yields no issues. It reports unknown keys with a suggestion
// and the accepted sibling keys, deprecated keys in use, and invalid values
// with their line and accepted values.
func Check(path string) (CheckResult, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return CheckResult{}, err
		}
		path = p
	}
	path = Expand(path)
	result := CheckResult{Path: path, Issues: []Issue{}, OK: true}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return CheckResult{Path: path}, err
	}
	result.Issues = checkBytes(path, raw)
	result.OK = true
	for _, is := range result.Issues {
		if is.Severity == SeverityError {
			result.OK = false
		}
	}
	return result, nil
}

func checkBytes(path string, raw []byte) []Issue {
	idx := scanTOMLines(raw)
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return []Issue{syntaxIssue(err, idx)}
	}
	var issues []Issue
	issues = append(issues, walkConfigKeys(doc, idx)...)

	// The map decode above catches syntax. The typed decode and validation now
	// find type errors and invalid values without annotations. The decode stops
	// at one type error, picked by map order, so typeIssues lists them all.
	if _, err := loadWithAnnotations(path, false, false); err != nil {
		if types := typeIssues(raw, idx); len(types) > 0 {
			issues = append(issues, types...)
		} else {
			issues = append(issues, loadErrorIssue(err, path, raw, doc, idx))
		}
	}
	sortIssues(issues)
	return issues
}

func sortIssues(issues []Issue) {
	sort.SliceStable(issues, func(i, j int) bool {
		li, lj := issues[i].Line, issues[j].Line
		if li == 0 {
			li = 1 << 30
		}
		if lj == 0 {
			lj = 1 << 30
		}
		if li != lj {
			return li < lj
		}
		return issues[i].Key < issues[j].Key
	})
}

func syntaxIssue(err error, idx *tomlLineIndex) Issue {
	var pe toml.ParseError
	if errors.As(err, &pe) {
		is := Issue{Severity: SeverityError, Key: pe.LastKey, Line: pe.Position.Line, Message: pe.Message}
		if is.Key == "" {
			is.Key = "<syntax>"
		}
		return is
	}
	line, key, msg := parseTomlErrorText(err.Error())
	if key == "" {
		key = "<syntax>"
	}
	return Issue{Severity: SeverityError, Key: key, Line: line, Message: msg}
}

func loadErrorIssue(err error, path string, raw []byte, doc map[string]any, idx *tomlLineIndex) Issue {
	text := err.Error()
	is := Issue{Severity: SeverityError}
	if line, key, msg := parseTomlErrorText(text); line > 0 && strings.Contains(text, "toml:") {
		is.Line = line
		if key != "" {
			is.Key = key
		}
		is.Message = msg
		if is.Line == 0 && is.Key != "" {
			is.Line = idx.lineFor(is.Key)
		}
	} else {
		msg := cleanLoadMessage(text, path)
		key, accepted := classifyValidation(msg, doc)
		is.Key = key
		is.Message = msg
		is.Accepted = accepted
		is.Line = idx.lineFor(key)
		if is.Line == 0 && key != "" {
			is.Line = idx.tableLineFor(key)
		}
		return is
	}
	if is.Key != "" {
		if def := schema.fieldDef(is.Key); def != nil {
			is.Accepted = def.Accepted
		} else if is.Key == "<syntax>" {
			is.Key = "<syntax>"
		}
	}
	if is.Line == 0 && is.Key != "" && is.Key != "<syntax>" {
		is.Line = idx.lineFor(is.Key)
	}
	if is.Key == "" {
		is.Key = "<config>"
	}
	return is
}

var tomlErrorRE = regexp.MustCompile(`toml: line (\d+)(?: \(last key "([^"]*)"\))?: (.*)$`)

func parseTomlErrorText(text string) (line int, key, msg string) {
	if i := strings.Index(text, "toml: "); i >= 0 {
		text = text[i:]
	}
	m := tomlErrorRE.FindStringSubmatch(text)
	if m == nil {
		return 0, "", text
	}
	line, _ = strconv.Atoi(m[1])
	return line, m[2], m[3]
}

func cleanLoadMessage(text, path string) string {
	if prefix := "config: parse " + path + ": "; strings.HasPrefix(text, prefix) {
		text = strings.TrimPrefix(text, prefix)
		if i := strings.Index(text, "toml: "); i >= 0 {
			text = text[i+len("toml: "):]
		}
	}
	text = strings.TrimPrefix(text, "config: ")
	return text
}

// walkConfigKeys reports unknown keys and deprecated keys in use.
func walkConfigKeys(doc map[string]any, idx *tomlLineIndex) []Issue {
	var issues []Issue
	var walk func(value any, node *schemaNode, path string)
	walkStruct := func(m map[string]any, n *schemaNode, path string) {
		for key, val := range m {
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			child, ok := n.children[key]
			if !ok {
				issues = append(issues, unknownKeyIssue(m, n, path, key, idx))
				continue
			}
			if child.field != nil && child.field.Deprecated != "" && !deprecatedValueIsDefault(childPath, val) {
				issues = append(issues, Issue{
					Severity: SeverityWarning,
					Key:      childPath,
					Line:     idx.lineFor(childPath),
					Message:  childPath + " is deprecated: " + child.field.Deprecated,
				})
			}
			walk(val, child, childPath)
		}
	}
	walk = func(value any, node *schemaNode, path string) {
		switch node.kind {
		case schemaStruct:
			if m, ok := value.(map[string]any); ok {
				walkStruct(m, node, path)
			}
		case schemaArrayStruct:
			for i, elem := range mapElements(value) {
				walkStruct(elem, node, fmt.Sprintf("%s[%d]", path, i))
			}
		case schemaLeaf, schemaArrayLeaf, schemaMap:
			// Values are checked by the typed decode and validation.
		}
	}
	walk(doc, schema.tree, "")
	return issues
}

// typeIssues reports every value whose TOML type does not fit its key. It
// decodes each known key on its own, so one mismatch does not hide the next.
// Unknown keys are left to walkConfigKeys.
func typeIssues(raw []byte, idx *tomlLineIndex) []Issue {
	var root map[string]toml.Primitive
	meta, err := toml.Decode(string(raw), &root)
	if err != nil {
		return nil
	}
	var issues []Issue
	var walk func(prim toml.Primitive, node *schemaNode, path string)
	// decode reports a value that does not fit typ.
	decode := func(prim toml.Primitive, typ reflect.Type, path string) {
		err := meta.PrimitiveDecode(prim, reflect.New(typ).Interface())
		if err == nil {
			return
		}
		line, _, msg := parseTomlErrorText(err.Error())
		if l := idx.lineFor(path); l > 0 {
			line = l
		}
		issues = append(issues, Issue{
			Severity: SeverityError,
			Key:      path,
			Line:     line,
			Message:  msg,
			Accepted: acceptedFor(path),
		})
	}
	// walkTable reports whether prim is a table. A nil map means it is not:
	// toml decodes any other value into a map without an error.
	walkTable := func(prim toml.Primitive, node *schemaNode, path string) bool {
		var table map[string]toml.Primitive
		if err := meta.PrimitiveDecode(prim, &table); err != nil || table == nil {
			return false
		}
		for key, val := range table {
			if child, ok := node.children[key]; ok {
				walk(val, child, path+"."+key)
			}
		}
		return true
	}
	walk = func(prim toml.Primitive, node *schemaNode, path string) {
		switch node.kind {
		case schemaStruct:
			if walkTable(prim, node, path) {
				return
			}
		case schemaArrayStruct:
			var elems []toml.Primitive
			if err := meta.PrimitiveDecode(prim, &elems); err == nil {
				for i, elem := range elems {
					elemPath := fmt.Sprintf("%s[%d]", path, i)
					if !walkTable(elem, node, elemPath) {
						decode(elem, node.typ.Elem(), elemPath)
					}
				}
				return
			}
		}
		decode(prim, node.typ, path)
	}
	for key, val := range root {
		if child, ok := schema.tree.children[key]; ok {
			walk(val, child, key)
		}
	}
	return issues
}

func unknownKeyIssue(m map[string]any, n *schemaNode, parent, key string, idx *tomlLineIndex) Issue {
	full := key
	if parent != "" {
		full = parent + "." + key
	}
	accepted := make([]string, 0, len(n.order))
	for _, sib := range n.order {
		if parent != "" {
			accepted = append(accepted, parent+"."+sib)
		} else {
			accepted = append(accepted, sib)
		}
	}
	msg := "unknown key " + strconv.Quote(full)
	if suggest := nearestKey(key, n.order); suggest != "" {
		if parent != "" {
			suggest = parent + "." + suggest
		}
		msg += "; did you mean " + strconv.Quote(suggest) + "?"
	}
	return Issue{
		Severity: SeverityError,
		Key:      full,
		Line:     idx.lineFor(full),
		Message:  msg,
		Accepted: strings.Join(accepted, ", "),
	}
}

func nearestKey(name string, candidates []string) string {
	best, bestDist := "", 1<<30
	for _, c := range candidates {
		d := editDistance(strings.ToLower(name), strings.ToLower(c))
		if d < bestDist {
			best, bestDist = c, d
		}
	}
	limit := len(name) / 3
	if limit < 2 {
		limit = 2
	}
	if bestDist <= limit {
		return best
	}
	return ""
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func mapElements(v any) []map[string]any {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]map[string]any, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		elem := rv.Index(i).Interface()
		if m, ok := elem.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func deprecatedValueIsDefault(path string, val any) bool {
	switch path {
	case "notifications.webhook_url":
		s, ok := val.(string)
		return ok && strings.TrimSpace(s) == ""
	case "notifications.webhook_format":
		s, ok := val.(string)
		if !ok {
			return false
		}
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "" || s == WebhookFormatSlack
	case "notifications.webhook_events":
		list := stringSliceFromAny(val)
		if list == nil {
			return false
		}
		if len(list) == 0 {
			return true
		}
		want := make(map[string]bool, len(WebhookEventNames()))
		for _, e := range WebhookEventNames() {
			want[e] = true
		}
		seen := make(map[string]bool, len(list))
		for _, item := range list {
			e := strings.ToLower(strings.TrimSpace(item))
			if !want[e] || seen[e] {
				return false
			}
			seen[e] = true
		}
		return len(seen) == len(want)
	}
	return true
}

func stringSliceFromAny(v any) []string {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]string, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		s, ok := rv.Index(i).Interface().(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

// annotateError appends the line and accepted values of a load error, keeping
// the original error text intact. Errors without a location are unchanged.
func annotateError(raw []byte, path string, err error) error {
	if err == nil {
		return nil
	}
	idx := scanTOMLines(raw)
	var doc map[string]any
	_, _ = toml.Decode(string(raw), &doc)
	text := err.Error()
	var key, accepted string
	line := 0
	if l, k, _ := parseTomlErrorText(text); l > 0 && strings.Contains(text, "toml:") {
		line, key = l, k
		if key != "" {
			if def := schema.fieldDef(key); def != nil {
				accepted = def.Accepted
			}
		}
	} else {
		msg := cleanLoadMessage(text, path)
		key, accepted = classifyValidation(msg, doc)
		line = idx.lineFor(key)
		if line == 0 && key != "" {
			line = idx.tableLineFor(key)
		}
	}
	var suffix string
	switch {
	case line > 0 && accepted != "":
		suffix = fmt.Sprintf(" (line %d; accepted: %s)", line, accepted)
	case line > 0:
		suffix = fmt.Sprintf(" (line %d)", line)
	case accepted != "":
		suffix = fmt.Sprintf(" (accepted: %s)", accepted)
	default:
		return err
	}
	return fmt.Errorf("%w%s", err, suffix)
}

// classifyValidation maps a validation message to its key path and accepted
// values. It never echoes secret values.
func classifyValidation(msg string, doc map[string]any) (key, accepted string) {
	msg = strings.TrimSpace(strings.TrimPrefix(msg, "config: "))

	// Custom agent entries first: their messages name the kind rather than
	// the array index.
	if strings.HasPrefix(msg, "agents.custom") || strings.HasPrefix(msg, "agentadapter") {
		return classifyCustomAgentError(msg, doc)
	}
	if strings.HasPrefix(msg, "notifications.webhooks") {
		return classifyWebhookError(msg)
	}
	if strings.HasPrefix(msg, "notifications.quiet_hours") {
		return classifyQuietHoursError(msg)
	}
	if strings.HasPrefix(msg, "notifications.desktop") {
		return "notifications.desktop.projects", acceptedFor("notifications.desktop.projects")
	}
	if strings.HasPrefix(msg, "auth.oidc:") {
		return classifyOIDCError(msg)
	}

	switch {
	case strings.HasPrefix(msg, "server: set token or token_sha256"):
		return "server.token_sha256", acceptedFor("server.token_sha256")
	case strings.HasPrefix(msg, "server: token_sha256"):
		return "server.token_sha256", acceptedFor("server.token_sha256")
	case strings.HasPrefix(msg, "server: auth "):
		return "server.auth", acceptedFor("server.auth")
	case strings.HasPrefix(msg, "log format must"):
		return "logs.format", acceptedFor("logs.format")
	case strings.Contains(msg, "[agent_user] or [container] enabled"):
		return "container.enabled", acceptedFor("container.enabled")
	case strings.HasPrefix(msg, "offline mode requires"):
		return "network.offline", acceptedFor("network.offline")
	case strings.Contains(msg, "runtime.host_rows"):
		return "runtime.host_rows", acceptedFor("runtime.host_rows")
	}

	// Most validation errors name their key path verbatim.
	best := ""
	for path := range schema.fields {
		if len(path) <= len(best) {
			continue
		}
		idx := strings.Index(msg, path)
		if idx < 0 {
			continue
		}
		end := idx + len(path)
		if end < len(msg) && (msg[end] == '_' || msg[end] == '-' || (msg[end] >= 'a' && msg[end] <= 'z')) {
			continue
		}
		best = path
	}
	if best != "" {
		return best, acceptedFor(best)
	}
	return "", ""
}

func acceptedFor(path string) string {
	if def := schema.fieldDef(path); def != nil {
		return def.Accepted
	}
	return ""
}

func classifyWebhookError(msg string) (string, string) {
	re := regexp.MustCompile(`notifications\.webhooks\[(\d+)\]`)
	sub := ""
	switch {
	case strings.Contains(msg, "name is required"), strings.Contains(msg, ": name "), strings.Contains(msg, "duplicate name"), strings.Contains(msg, "taken by notifications.webhook_url"):
		sub = "name"
	case strings.Contains(msg, "url is required"), strings.Contains(msg, ": url"), strings.Contains(msg, "url: "):
		sub = "url"
	case strings.Contains(msg, ": format: "), strings.Contains(msg, "format:"):
		sub = "format"
	case strings.Contains(msg, ": events: "):
		sub = "events"
	case strings.Contains(msg, "digest"):
		sub = "digest"
	case strings.Contains(msg, "projects"):
		sub = "projects"
	}
	if m := re.FindStringSubmatch(msg); m != nil {
		key := "notifications.webhooks[" + m[1] + "]"
		if sub != "" {
			key += "." + sub
		}
		return key, acceptedFor(key)
	}
	// The legacy "default" destination's routing error.
	if strings.Contains(msg, "notifications.webhooks (default)") {
		if sub == "digest" || strings.Contains(msg, "digest") {
			return "notifications.webhook_url", "valid digest interval"
		}
		return "notifications.webhook_url", acceptedFor("notifications.webhook_url")
	}
	return "notifications.webhook_url", acceptedFor("notifications.webhook_url")
}

func classifyQuietHoursError(msg string) (string, string) {
	sub := ""
	switch {
	case strings.Contains(msg, "all_day"):
		sub = "all_day"
	case strings.Contains(msg, "timezone"):
		sub = "timezone"
	case strings.Contains(msg, "start:"):
		sub = "start"
	case strings.Contains(msg, "end:"):
		sub = "end"
	case strings.Contains(msg, "start and end"), strings.Contains(msg, "start and end are the same time"):
		sub = "start"
	case strings.Contains(msg, "enabled quiet hours"):
		sub = "enabled"
	default:
		sub = "start"
	}
	key := "notifications.quiet_hours"
	if sub != "" {
		key += "." + sub
	}
	return key, acceptedFor(key)
}

func classifyOIDCError(msg string) (string, string) {
	rest := strings.TrimPrefix(msg, "auth.oidc:")
	sub := ""
	switch {
	case strings.Contains(rest, "client_secret"):
		sub = "client_secret"
	case strings.HasPrefix(rest, " issuer"), strings.Contains(rest, "issuer:"), strings.Contains(rest, "issuer must"):
		sub = "issuer"
	case strings.Contains(rest, "client_id"):
		sub = "client_id"
	case strings.Contains(rest, "label"):
		sub = "label"
	case strings.Contains(rest, "allowed_domains"):
		sub = "allowed_domains"
	case strings.Contains(rest, "allowed_groups"):
		sub = "allowed_groups"
	case strings.Contains(rest, "scopes"):
		sub = "scopes"
	case strings.Contains(rest, "accounts"):
		sub = "accounts"
	case strings.Contains(rest, "default_role"):
		sub = "default_role"
	case strings.Contains(rest, "groups_claim"):
		sub = "groups_claim"
	default:
		sub = "issuer"
	}
	key := "auth.oidc." + sub
	return key, acceptedFor(key)
}

var (
	customKindBracketRE = regexp.MustCompile(`agents\.custom\[([^\]]+)\]`)
	adapterKindRE       = regexp.MustCompile(`agentadapter\[([^\]]+)\]`)
	adapterStatusRE     = regexp.MustCompile(`status\.([a-z_]+)`)
)

func classifyCustomAgentError(msg string, doc map[string]any) (string, string) {
	kind := ""
	if m := customKindBracketRE.FindStringSubmatch(msg); m != nil {
		kind = m[1]
	} else if m := adapterKindRE.FindStringSubmatch(msg); m != nil {
		kind = m[1]
	}
	index := customAgentIndex(doc, kind)
	prefix := "agents.custom"
	if index >= 0 {
		prefix = fmt.Sprintf("agents.custom[%d]", index)
	}
	sub := ""
	switch {
	case strings.Contains(msg, "unknown preset"):
		sub = "preset"
	case strings.Contains(msg, "adapter_file"):
		sub = "adapter_file"
	case strings.Contains(msg, "kind "):
		sub = "kind"
	case strings.Contains(msg, "binary is required"):
		sub = "binary"
	case strings.Contains(msg, "transcripts must"):
		sub = "transcripts"
	case strings.Contains(msg, "protocol "):
		sub = "protocol"
	case strings.Contains(msg, "transcript.format"):
		sub = "transcript.format"
	case strings.Contains(msg, "dialog.layout"):
		sub = "dialog.layout"
	case adapterStatusRE.MatchString(msg):
		sub = "status." + adapterStatusRE.FindStringSubmatch(msg)[1]
	case strings.Contains(msg, "agentadapter: kind"):
		sub = "kind"
	}
	key := prefix
	if sub != "" {
		key += "." + sub
	}
	return key, acceptedFor(key)
}

func customAgentIndex(doc map[string]any, kind string) int {
	if doc == nil {
		return 0
	}
	agents, ok := doc["agents"].(map[string]any)
	if !ok {
		return 0
	}
	items := mapElements(agents["custom"])
	if len(items) == 0 {
		return -1
	}
	if kind != "" {
		for i, item := range items {
			if s, ok := item["kind"].(string); ok && strings.TrimSpace(s) == kind {
				return i
			}
		}
	}
	return 0
}

// --- TOML line scanner ------------------------------------------------------

type tomlLineIndex struct {
	lines  map[string]int
	arrays map[string]int
}

func (idx *tomlLineIndex) lineFor(path string) int {
	if path == "" {
		return 0
	}
	if line := idx.lines[path]; line > 0 {
		return line
	}
	// Walk up path components, dropping a trailing index or field.
	p := path
	for p != "" {
		cut := strings.LastIndex(p, ".")
		if strings.HasSuffix(p, "]") {
			cut = strings.LastIndex(p, "[")
		}
		if cut < 0 {
			break
		}
		p = p[:cut]
		if line := idx.lines[p]; line > 0 {
			return line
		}
	}
	return 0
}

func (idx *tomlLineIndex) tableLineFor(path string) int {
	// Try each ancestor's table-style key line (for example an array element
	// header) and the root line.
	p := stripIndices(path)
	if line := idx.lines[p]; line > 0 {
		return line
	}
	return 0
}

type scanState struct {
	quote byte // 0, '"', '\'', 'B' (multiline basic), 'L' (multiline literal)
	depth int
}

func scanTOMLines(raw []byte) *tomlLineIndex {
	idx := &tomlLineIndex{lines: make(map[string]int), arrays: make(map[string]int)}
	current := ""
	var st scanState
	lines := strings.Split(string(raw), "\n")
	resolve := func(segs []string) string {
		path := ""
		for _, seg := range segs {
			if path == "" {
				path = seg
			} else {
				path += "." + seg
			}
			if n := idx.arrays[path]; n > 0 {
				path = fmt.Sprintf("%s[%d]", path, n-1)
			}
		}
		return path
	}
	resolveParent := func(segs []string) string {
		if len(segs) == 0 {
			return ""
		}
		return resolve(segs[:len(segs)-1])
	}
	join := func(parent, seg string) string {
		if parent == "" {
			return seg
		}
		return parent + "." + seg
	}
	for i, rawLine := range lines {
		lineNo := i + 1
		line := strings.TrimSuffix(rawLine, "\r")
		if st.quote == 0 && st.depth == 0 {
			trimmed := strings.TrimLeft(line, " \t")
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "[[") {
				if name, ok := tableHeaderName(trimmed, true); ok {
					segs := splitTomlKey(name)
					parent := resolveParent(segs)
					base := join(parent, segs[len(segs)-1])
					idx.arrays[base]++
					current = fmt.Sprintf("%s[%d]", base, idx.arrays[base]-1)
					idx.lines[current] = lineNo
				}
				continue
			}
			if strings.HasPrefix(trimmed, "[") {
				if name, ok := tableHeaderName(trimmed, false); ok {
					segs := splitTomlKey(name)
					current = resolve(segs)
					idx.lines[current] = lineNo
				}
				continue
			}
			keyStr, rest, ok := splitKeyValue(trimmed)
			if ok {
				segs := splitTomlKey(keyStr)
				if len(segs) > 0 {
					p := current
					for _, seg := range segs {
						p = join(p, seg)
						idx.lines[p] = lineNo
					}
				}
				scanStateLine(rest, &st)
			}
			continue
		}
		scanStateLine(line, &st)
	}
	return idx
}

func tableHeaderName(trimmed string, array bool) (string, bool) {
	open, close := "[", "]"
	if array {
		open, close = "[[", "]]"
	}
	if !strings.HasPrefix(trimmed, open) {
		return "", false
	}
	start := len(open)
	var quote byte
	for i := start; i < len(trimmed); i++ {
		c := trimmed[i]
		if quote != 0 {
			if quote == '"' && c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if strings.HasPrefix(trimmed[i:], close) {
			return trimmed[start:i], true
		}
	}
	return "", false
}

func splitKeyValue(line string) (key, rest string, ok bool) {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if quote == '"' && c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '=' {
			return strings.TrimSpace(line[:i]), line[i+1:], true
		}
	}
	return "", "", false
}

func splitTomlKey(s string) []string {
	var out []string
	var b strings.Builder
	var quote byte
	flush := func() {
		part := strings.TrimSpace(b.String())
		if len(part) >= 2 && (part[0] == '"' || part[0] == '\'') {
			if part[0] == '"' {
				if unq, err := strconv.Unquote(part); err == nil {
					part = unq
				} else {
					part = strings.Trim(part, `"`)
				}
			} else {
				part = part[1 : len(part)-1]
			}
		}
		out = append(out, part)
		b.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			b.WriteByte(c)
			if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			b.WriteByte(c)
		case '.':
			flush()
		default:
			b.WriteByte(c)
		}
	}
	flush()
	return out
}

func scanStateLine(line string, st *scanState) {
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch st.quote {
		case 0:
			switch c {
			case '#':
				return
			case '"':
				if i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
					st.quote = 'B'
					i += 2
				} else {
					st.quote = '"'
				}
			case '\'':
				if i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
					st.quote = 'L'
					i += 2
				} else {
					st.quote = '\''
				}
			case '[', '{':
				st.depth++
			case ']', '}':
				if st.depth > 0 {
					st.depth--
				}
			}
		case '"':
			if c == '\\' {
				i++
			} else if c == '"' {
				st.quote = 0
			}
		case '\'':
			if c == '\'' {
				st.quote = 0
			}
		case 'B':
			if c == '\\' {
				i++
			} else if c == '"' && i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
				st.quote = 0
				i += 2
			}
		case 'L':
			if c == '\'' && i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
				st.quote = 0
				i += 2
			}
		}
	}
	// A single-line quote cannot span a newline in valid TOML.
	if st.quote == '"' || st.quote == '\'' {
		st.quote = 0
	}
}
