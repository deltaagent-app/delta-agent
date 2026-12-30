package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Presence reports which keys config.toml at path defines explicitly. A
// missing file has none. Paths use schema form, including array indices such
// as notifications.webhooks[0].name.
func Presence(path string) (map[string]bool, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	path = Expand(path)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return nil, err
	}
	return presenceFromDoc(doc), nil
}

func presenceFromDoc(doc map[string]any) map[string]bool {
	out := make(map[string]bool)
	var walk func(v any, node *schemaNode, path string)
	walk = func(v any, node *schemaNode, path string) {
		if v == nil {
			return
		}
		rv := reflect.ValueOf(v)
		for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return
			}
			rv = rv.Elem()
		}
		switch rv.Kind() {
		case reflect.Map:
			if rv.Type().Key().Kind() != reflect.String {
				return
			}
			iter := rv.MapRange()
			for iter.Next() {
				key := iter.Key().String()
				childPath := key
				if path != "" {
					childPath = path + "." + key
				}
				out[childPath] = true
				var child *schemaNode
				if node != nil && (node.kind == schemaStruct || node.kind == schemaArrayStruct) {
					child = node.children[key]
				}
				walk(iter.Value().Interface(), child, childPath)
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < rv.Len(); i++ {
				elemPath := fmt.Sprintf("%s[%d]", path, i)
				out[elemPath] = true
				walk(rv.Index(i).Interface(), node, elemPath)
			}
		}
	}
	walk(doc, schema.tree, "")
	return out
}

// ShowData is everything config show renders: the file configuration, the
// effective one (the same when Settings overrides are not applied), the
// accepted overrides and which keys config.toml set.
type ShowData struct {
	Path      string
	Effective bool
	File      Config
	Active    Config
	Overrides Overrides
	Presence  map[string]bool
	// Skipped names stored overrides that no longer apply; the file value is
	// shown for them, as the server does.
	Skipped []string
}

// ShowValue is one value with its source in config show --json.
type ShowValue struct {
	Value     any    `json:"value"`
	Source    string `json:"source"`
	FileValue any    `json:"file_value,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
}

// ShowReport is the JSON report of config show.
type ShowReport struct {
	Path             string               `json:"path"`
	Effective        bool                 `json:"effective"`
	Values           map[string]ShowValue `json:"values"`
	SkippedOverrides []string             `json:"skipped_overrides,omitempty"`
}

const (
	showSourceFile     = "file"
	showSourceDefault  = "default"
	showSourceOverride = "settings override"
)

// overrideKeyForPath maps a config key to the Settings override key that
// replaces it, if any.
func overrideKeyForPath(path string) string {
	switch path {
	case "queue.max_concurrent":
		return KeyQueueMaxConcurrent
	case "queue.max_per_repo":
		return KeyQueueMaxPerRepo
	case "git.worktrees":
		return KeyGitWorktrees
	case "network.offline":
		return KeyNetworkOffline
	case "pricing.refresh":
		return KeyPricingRefresh
	case "ui.notifications":
		return KeyUINotifications
	case "storage.retention_days":
		return KeyRetentionDays
	case "storage.trim_tool_output_days":
		return KeyTrimToolOutputDays
	case "runtime.backend":
		return KeyRuntimeBackend
	case "agents.allowed":
		return KeyAgentsAllowed
	case "agents.other_models":
		return KeyAgentsOtherModels
	case "modules.enabled":
		return KeyModulesEnabled
	case "notifications.public_url":
		return KeyPublicURL
	case "auth.require":
		return KeyAuthRequire
	case "notifications.quiet_hours.enabled", "notifications.quiet_hours.start",
		"notifications.quiet_hours.end", "notifications.quiet_hours.all_day",
		"notifications.quiet_hours.timezone":
		return KeyQuietHours
	case "notifications.desktop.projects", "notifications.desktop.ignore_quiet_hours":
		return KeyDesktop
	case "auth.oidc.issuer", "auth.oidc.client_id", "auth.oidc.label", "auth.oidc.scopes",
		"auth.oidc.allowed_domains", "auth.oidc.allowed_groups", "auth.oidc.groups_claim",
		"auth.oidc.accounts", "auth.oidc.default_role":
		return KeyAuthOIDC
	case "voice.transcribe_url", "voice.provider", "voice.model", "voice.language":
		return KeyVoice
	}
	return ""
}

// overrideKeyFor returns the override key that sources path in d, applying the
// legacy destination's rule: the three [notifications] webhook_* keys are
// replaced only while config.toml itself defines a legacy destination.
func overrideKeyFor(d ShowData, path string) string {
	if !d.Effective || !d.Overrides.hasAny() {
		return ""
	}
	switch path {
	case "notifications.webhook_url", "notifications.webhook_events", "notifications.webhook_format":
		if _, ok := d.Overrides.Webhooks[LegacyWebhookName]; !ok {
			return ""
		}
		if _, inFile := d.File.Notifications.WebhookDestination(LegacyWebhookName); !inFile {
			return ""
		}
		return WebhookSettingKey(LegacyWebhookName)
	}
	return overrideKeyForPath(path)
}

func (ov Overrides) hasAny() bool {
	return ov.MaxConcurrent != nil || ov.MaxPerRepo != nil || ov.Worktrees != nil ||
		ov.Notifications != nil || ov.RetentionDays != nil || ov.TrimToolOutputDays != nil ||
		ov.NetworkOffline != nil || ov.PricingRefresh != nil || ov.RuntimeBackend != nil ||
		ov.AgentsAllowed != nil || ov.AgentsOtherModels != nil || ov.QuietHours != nil || ov.PublicURL != nil ||
		ov.Desktop != nil || ov.ModulesEnabled != nil || ov.AuthRequire != nil ||
		ov.AuthOIDC != nil || ov.Voice != nil || len(ov.Webhooks) > 0
}

func showSourceFor(d ShowData, path string) (source string, fileValue any, hasFile bool) {
	if key := overrideKeyFor(d, path); key != "" && d.Overrides.Has(key) {
		if d.Presence[path] {
			if v, ok := showBaseRawValue(d, path); ok {
				return showSourceOverride, v, true
			}
		}
		return showSourceOverride, nil, false
	}
	if d.Presence[path] {
		return showSourceFile, nil, false
	}
	return showSourceDefault, nil, false
}

func showBaseRawValue(d ShowData, path string) (any, bool) {
	sec, f := findSchemaField(path)
	if sec == nil || f == nil {
		return nil, false
	}
	return publicShowValue(path, rawFieldValue(d.File, *sec, *f)), true
}

func findSchemaField(path string) (*SectionDef, *FieldDef) {
	for i := range schema.sections {
		sec := &schema.sections[i]
		for j := range sec.Fields {
			if sec.Fields[j].fullPath(sec.Path) == path {
				return sec, &sec.Fields[j]
			}
		}
	}
	return nil, nil
}

func rawFieldValue(c Config, sec SectionDef, f FieldDef) any {
	if f.Value != nil {
		return f.Value(c)
	}
	v, ok := lookupConfigValue(c, f.fullPath(sec.Path))
	if !ok {
		return nil
	}
	return derefAny(v)
}

func derefAny(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return reflect.Zero(rv.Type().Elem()).Interface()
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || !rv.CanInterface() {
		return nil
	}
	return rv.Interface()
}

func publicShowValue(path string, v any) any {
	switch path {
	case "server.token", "server.token_sha256":
		if s, ok := v.(string); ok {
			if s == "" {
				return ""
			}
			return "<redacted>"
		}
		return v
	case "notifications.webhook_url":
		if s, ok := v.(string); ok {
			if s == "" {
				return ""
			}
			return RedactWebhookURL(s)
		}
		return v
	}
	if strings.HasPrefix(path, "notifications.webhooks") && strings.HasSuffix(path, ".url") {
		if s, ok := v.(string); ok {
			if s == "" {
				return ""
			}
			return RedactWebhookURL(s)
		}
	}
	return v
}

func formatShowValue(path string, v any) string {
	return tomlValue(publicShowValue(path, v))
}

// RenderShow renders config show as commented TOML-like text.
func RenderShow(d ShowData) string {
	var b strings.Builder
	mode := "config.toml with defaults"
	if d.Effective {
		mode = "effective configuration (config.toml with Settings overrides)"
	}
	fmt.Fprintf(&b, "# %s\n", mode)
	if d.Path != "" {
		fmt.Fprintf(&b, "# config: %s\n", d.Path)
	}
	b.WriteString("# source: file = set in config.toml; default = built-in default; settings override = stored by Settings\n")
	for _, w := range d.Skipped {
		for _, line := range strings.Split(w, "\n") {
			if strings.TrimSpace(line) != "" {
				fmt.Fprintf(&b, "# warning: skipped settings override: %s\n", line)
			}
		}
	}
	firstBlock := true
	beginBlock := func() {
		if !firstBlock {
			b.WriteByte('\n')
		}
		firstBlock = false
	}
	writeSource := func(source string, fileValue any, hasFile bool, path string) {
		switch source {
		case showSourceOverride:
			if hasFile {
				fmt.Fprintf(&b, "# source: settings override (config.toml: %s)\n", formatShowValue(path, fileValue))
			} else {
				b.WriteString("# source: settings override (not in config.toml)\n")
			}
		default:
			fmt.Fprintf(&b, "# source: %s\n", source)
		}
	}

	for _, sec := range schema.sections {
		switch {
		case sec.Path == "agents.custom":
			writeCustomAgentsText(&b, d, beginBlock, writeSource)
			continue
		case sec.Path == "notifications.webhooks":
			writeWebhooksText(&b, d, beginBlock, writeSource)
			continue
		case strings.HasPrefix(sec.Path, "agents.custom."):
			continue
		}
		beginBlock()
		fmt.Fprintf(&b, "[%s]\n", sec.Path)
		for _, f := range sec.Fields {
			path := f.fullPath(sec.Path)
			if path == "auth.oidc.client_secret" {
				b.WriteString("# client_secret: set under Settings › Users; never read from config.toml or shown\n")
				continue
			}
			raw := rawFieldValue(d.Active, sec, f)
			source, fileVal, hasFile := showSourceFor(d, path)
			writeSource(source, fileVal, hasFile, path)
			fmt.Fprintf(&b, "%s = %s\n", f.Key, formatShowValue(path, raw))
		}
		if sec.Path == "notifications" && d.Effective {
			writeLegacyDefaultOverride(&b, d)
		}
	}
	return b.String()
}

func writeLegacyDefaultOverride(b *strings.Builder, d ShowData) {
	ov, ok := d.Overrides.Webhooks[LegacyWebhookName]
	if !ok {
		return
	}
	if _, inFile := d.File.Notifications.WebhookDestination(LegacyWebhookName); !inFile {
		return
	}
	if ov.Removed {
		fileDest, _ := d.File.Notifications.WebhookDestination(LegacyWebhookName)
		b.WriteString("# removed by settings override: notifications.webhooks.default (from notifications.webhook_url)\n")
		fmt.Fprintf(b, "# config.toml: url = %s\n", formatShowValue("notifications.webhook_url", fileDest.URL))
		return
	}
	if len(ov.Projects) > 0 || ov.Digest != "" || ov.IgnoreQuietHours {
		fmt.Fprintf(b, "# settings override for destination \"default\": projects = %s, digest = %q, ignore_quiet_hours = %t\n",
			tomlStrings(ov.Projects), ov.Digest, ov.IgnoreQuietHours)
	}
}

func writeCustomAgentsText(b *strings.Builder, d ShowData, beginBlock func(), writeSource func(string, any, bool, string)) {
	custom := d.Active.Agents.Custom
	if len(custom) == 0 {
		return
	}
	topSec := sectionByPath("agents.custom")
	nested := []struct {
		path string
		key  string
		tag  string
	}{
		{"agents.custom.transcript", "transcript", "Transcript"},
		{"agents.custom.transcript.usage", "transcript.usage", "Transcript.Usage"},
		{"agents.custom.status", "status", "Status"},
		{"agents.custom.dialog", "dialog", "Dialog"},
	}
	for i := range custom {
		ca := custom[i]
		beginBlock()
		b.WriteString("[[agents.custom]]\n")
		for _, f := range topSec.Fields {
			path := fmt.Sprintf("agents.custom[%d].%s", i, f.Key)
			val, _ := lookupStructValue(ca, f.Key)
			source := showSourceDefault
			if d.Presence[path] {
				source = showSourceFile
			}
			writeSource(source, nil, false, path)
			fmt.Fprintf(b, "%s = %s\n", f.Key, formatShowValue(path, val))
		}
		for _, n := range nested {
			sec := sectionByPath(n.path)
			active := anyNonZero(lookupStructField(ca, n.tag)) || hasPresencePrefix(d.Presence, fmt.Sprintf("agents.custom[%d].%s", i, n.key))
			if !active {
				continue
			}
			fmt.Fprintf(b, "[%s]\n", n.path)
			prefix := fmt.Sprintf("agents.custom[%d].%s.", i, n.key)
			for _, f := range sec.Fields {
				path := prefix + f.Key
				rel := n.key + "." + f.Key
				val, _ := lookupStructValue(ca, rel)
				source := showSourceDefault
				if d.Presence[path] {
					source = showSourceFile
				}
				writeSource(source, nil, false, path)
				fmt.Fprintf(b, "%s = %s\n", f.Key, formatShowValue(path, val))
			}
		}
	}
}

func writeWebhooksText(b *strings.Builder, d ShowData, beginBlock func(), writeSource func(string, any, bool, string)) {
	sec := sectionByPath("notifications.webhooks")
	for _, dest := range d.Active.Notifications.Webhooks {
		beginBlock()
		b.WriteString("[[notifications.webhooks]]\n")
		overrideKey := WebhookSettingKey(dest.Name)
		isOverride := d.Effective && d.Overrides.Has(overrideKey)
		var baseDest WebhookDestination
		inBase := false
		baseIdx := -1
		for i, w := range d.File.Notifications.Webhooks {
			if w.Name == dest.Name {
				baseDest, inBase, baseIdx = w, true, i
				break
			}
		}
		for _, f := range sec.Fields {
			path := fmt.Sprintf("notifications.webhooks.%s.%s", dest.Name, f.Key)
			val := webhookFieldValue(dest, f.Key)
			source := showSourceDefault
			var fileVal any
			hasFile := false
			switch {
			case isOverride:
				source = showSourceOverride
				if inBase {
					fileVal = publicShowValue("notifications.webhooks.url", webhookFieldValue(baseDest, f.Key))
					hasFile = true
				}
			case baseIdx >= 0 && d.Presence[fmt.Sprintf("notifications.webhooks[%d].%s", baseIdx, f.Key)]:
				source = showSourceFile
			}
			writeSource(source, fileVal, hasFile, path)
			fmt.Fprintf(b, "%s = %s\n", f.Key, formatShowValue(path, val))
		}
	}

	// Destinations config.toml defines that Settings removed.
	var removed []WebhookDestination
	for _, dest := range d.File.Notifications.WebhookDestinations() {
		if dest.Legacy {
			continue
		}
		ov, ok := d.Overrides.Webhooks[dest.Name]
		if d.Effective && ok && ov.Removed {
			removed = append(removed, dest)
		}
	}
	sort.Slice(removed, func(i, j int) bool { return removed[i].Name < removed[j].Name })
	for _, dest := range removed {
		beginBlock()
		fmt.Fprintf(b, "# removed by settings override: notifications.webhooks.%s\n", dest.Name)
		fmt.Fprintf(b, "# config.toml: name = %q, url = %s, format = %q, events = %s, projects = %s, digest = %q, ignore_quiet_hours = %t\n",
			dest.Name, formatShowValue("notifications.webhooks.url", dest.URL), dest.Format,
			tomlStrings(dest.Events), tomlStrings(dest.Projects), dest.Digest, dest.IgnoreQuietHours)
	}
}

func webhookFieldValue(d WebhookDestination, field string) any {
	switch field {
	case "name":
		return d.Name
	case "url":
		return d.URL
	case "format":
		return d.Format
	case "events":
		return d.Events
	case "projects":
		return d.Projects
	case "digest":
		return d.Digest
	case "ignore_quiet_hours":
		return d.IgnoreQuietHours
	}
	return nil
}

func sectionByPath(path string) *SectionDef {
	for i := range schema.sections {
		if schema.sections[i].Path == path {
			return &schema.sections[i]
		}
	}
	return &SectionDef{Path: path}
}

// lookupStructValue reads a dotted toml-tagged field path from a struct value.
func lookupStructValue(v any, dotted string) (any, bool) {
	rv := reflect.ValueOf(v)
	for _, part := range strings.Split(dotted, ".") {
		for rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return nil, false
			}
			rv = rv.Elem()
		}
		if !rv.IsValid() || rv.Kind() != reflect.Struct {
			return nil, false
		}
		found := false
		t := rv.Type()
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if sf.PkgPath != "" {
				continue
			}
			tag := strings.Split(sf.Tag.Get("toml"), ",")[0]
			if tag == part {
				rv = rv.Field(i)
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return reflect.Zero(rv.Type().Elem()).Interface(), true
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || !rv.CanInterface() {
		return nil, false
	}
	return rv.Interface(), true
}

func lookupStructField(v any, name string) any {
	val, _ := lookupStructValue(v, name)
	return val
}

func anyNonZero(v any) bool {
	if v == nil {
		return false
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	return rv.IsValid() && !rv.IsZero()
}

// BuildShowReport builds the JSON view of config show.
func BuildShowReport(d ShowData) ShowReport {
	rep := ShowReport{
		Path:             d.Path,
		Effective:        d.Effective,
		Values:           make(map[string]ShowValue),
		SkippedOverrides: d.Skipped,
	}
	for _, sec := range schema.sections {
		if sec.Path == "agents.custom" || sec.Path == "notifications.webhooks" ||
			strings.HasPrefix(sec.Path, "agents.custom.") {
			continue
		}
		for _, f := range sec.Fields {
			path := f.fullPath(sec.Path)
			if path == "auth.oidc.client_secret" {
				continue
			}
			raw := rawFieldValue(d.Active, sec, f)
			source, fileVal, hasFile := showSourceFor(d, path)
			sv := ShowValue{Value: publicShowValue(path, raw), Source: source}
			if hasFile {
				sv.FileValue = publicShowValue(path, fileVal)
			}
			rep.Values[path] = sv
		}
	}
	if len(d.Active.Agents.Custom) > 0 {
		out := make([]map[string]any, 0, len(d.Active.Agents.Custom))
		for _, ca := range d.Active.Agents.Custom {
			out = append(out, structToTOMLMap(ca))
		}
		source := showSourceDefault
		if hasPresencePrefix(d.Presence, "agents.custom") {
			source = showSourceFile
		}
		rep.Values["agents.custom"] = ShowValue{Value: out, Source: source}
	}
	for _, dest := range d.Active.Notifications.Webhooks {
		addWebhookValue(rep.Values, d, dest, false)
	}
	// A Settings override of the legacy destination can also carry routing
	// (projects, digest, quiet hours), which the three legacy keys do not show.
	if d.Effective {
		if _, ok := d.Overrides.Webhooks[LegacyWebhookName]; ok {
			if fileDest, inFile := d.File.Notifications.WebhookDestination(LegacyWebhookName); inFile {
				sv := ShowValue{Source: showSourceOverride, FileValue: webhookJSONValue(fileDest)}
				ov := d.Overrides.Webhooks[LegacyWebhookName]
				if ov.Removed {
					sv.Removed = true
				} else if active, ok := d.Active.Notifications.WebhookDestination(LegacyWebhookName); ok {
					sv.Value = webhookJSONValue(active)
				}
				rep.Values[WebhookSettingKey(LegacyWebhookName)] = sv
			}
		}
	}
	var removed []WebhookDestination
	for _, dest := range d.File.Notifications.Webhooks {
		ov, ok := d.Overrides.Webhooks[dest.Name]
		if d.Effective && ok && ov.Removed {
			removed = append(removed, dest)
		}
	}
	sort.Slice(removed, func(i, j int) bool { return removed[i].Name < removed[j].Name })
	for _, dest := range removed {
		addWebhookValue(rep.Values, d, dest, true)
	}
	return rep
}

func addWebhookValue(values map[string]ShowValue, d ShowData, dest WebhookDestination, removed bool) {
	key := "notifications.webhooks." + dest.Name
	overrideKey := WebhookSettingKey(dest.Name)
	isOverride := d.Effective && d.Overrides.Has(overrideKey)
	var baseDest WebhookDestination
	inBase := false
	for _, w := range d.File.Notifications.Webhooks {
		if w.Name == dest.Name {
			baseDest, inBase = w, true
			break
		}
	}
	source := showSourceDefault
	switch {
	case isOverride:
		source = showSourceOverride
	case inBase:
		source = showSourceFile
	}
	sv := ShowValue{Source: source, Removed: removed}
	if removed {
		sv.Value = nil
	} else {
		sv.Value = webhookJSONValue(dest)
	}
	if isOverride && inBase {
		sv.FileValue = webhookJSONValue(baseDest)
	}
	values[key] = sv
}

func hasPresencePrefix(presence map[string]bool, prefix string) bool {
	for k := range presence {
		if k == prefix || strings.HasPrefix(k, prefix+".") || strings.HasPrefix(k, prefix+"[") {
			return true
		}
	}
	return false
}

func webhookJSONValue(d WebhookDestination) map[string]any {
	events := append([]string{}, d.Events...)
	projects := append([]string{}, d.Projects...)
	return map[string]any{
		"name":               d.Name,
		"url":                RedactWebhookURL(d.URL),
		"format":             d.Format,
		"events":             events,
		"projects":           projects,
		"digest":             d.Digest,
		"ignore_quiet_hours": d.IgnoreQuietHours,
	}
}

// RenderShowJSON renders config show --json.
func RenderShowJSON(d ShowData) ([]byte, error) {
	rep := BuildShowReport(d)
	out, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func structToTOMLMap(v any) map[string]any {
	out := make(map[string]any)
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return out
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return out
	}
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if sf.PkgPath != "" {
			continue
		}
		tag := strings.Split(sf.Tag.Get("toml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		out[tag] = jsonFriendlyValue(rv.Field(i))
	}
	return out
}

func jsonFriendlyValue(rv reflect.Value) any {
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Struct:
		return structToTOMLMap(rv.Interface())
	case reflect.Slice:
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i] = jsonFriendlyValue(rv.Index(i))
		}
		return out
	case reflect.Map:
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[fmt.Sprint(iter.Key().Interface())] = jsonFriendlyValue(iter.Value())
		}
		return out
	default:
		if rv.CanInterface() {
			return rv.Interface()
		}
		return nil
	}
}
