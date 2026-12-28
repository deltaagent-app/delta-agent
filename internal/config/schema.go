package config

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/modules"
)

// How a setting takes effect. The reference page and config show use these
// labels; RestartSettings derives the narrower list of settings the Settings
// page calls file-only.
const (
	ApplyLive     = "live"
	ApplyLiveIdle = "live (idle)"
	ApplyRestart  = "restart"
)

// FieldDef is the metadata of one TOML key. It is the single source for the
// generated reference page, the commented default file, the key checker and
// config show.
type FieldDef struct {
	// Key is the TOML key inside its section.
	Key string
	// Default is the documented default: a TOML literal for commented
	// default-file lines, descriptive text otherwise.
	Default string
	// Accepted describes the values the key accepts.
	Accepted string
	// Values enumerates accepted string values when the key is an enum.
	Values []string
	// Apply is ApplyLive, ApplyLiveIdle or ApplyRestart.
	Apply string
	// Description is the reference page's explanation.
	Description string
	// Deprecated, when non-empty, is why the key is deprecated and what to use
	// instead.
	Deprecated string
	// Secret marks a value config show never prints.
	Secret bool
	// RestartOrder places the key in RestartSettings(); 0 leaves it out.
	RestartOrder int
	// Notes are raw comment lines printed before the key in the default file.
	Notes []string
	// After are raw lines printed after the key in the default file.
	After []string
	// Trailing is printed verbatim after the value in the default file.
	Trailing string
	// Commented renders the key as a commented default line.
	Commented bool
	// OmitDefault leaves the key out of the written default file.
	OmitDefault bool
	// Value extracts the value from a Config when reflection by path is not
	// enough (methods, fallback defaults).
	Value func(Config) any
}

// SectionDef is one TOML table's metadata, in default-file order.
type SectionDef struct {
	Path          string
	Description   string
	HeaderComment string
	// DefaultStyle is "", "example" (only Example lines are written) or
	// "omit" (not written to the default file).
	DefaultStyle string
	Example      []string
	Fields       []FieldDef
}

func (f FieldDef) fullPath(section string) string { return section + "." + f.Key }

func field(key, def, accepted, apply, desc string) FieldDef {
	return FieldDef{Key: key, Default: def, Accepted: accepted, Apply: apply, Description: desc}
}

func (f FieldDef) withNotes(lines ...string) FieldDef { f.Notes = lines; return f }
func (f FieldDef) withAfter(lines ...string) FieldDef { f.After = lines; return f }
func (f FieldDef) withTrailing(t string) FieldDef     { f.Trailing = t; return f }
func (f FieldDef) commented() FieldDef                { f.Commented = true; return f }
func (f FieldDef) omitted() FieldDef                  { f.OmitDefault = true; return f }
func (f FieldDef) secret() FieldDef                   { f.Secret = true; return f }
func (f FieldDef) deprecated(msg string) FieldDef     { f.Deprecated = msg; return f }
func (f FieldDef) restart(order int) FieldDef         { f.RestartOrder = order; return f }
func (f FieldDef) values(values ...string) FieldDef   { f.Values = values; return f }
func (f FieldDef) value(fn func(Config) any) FieldDef { f.Value = fn; return f }

// schemaData indexes the ordered schema metadata and the reflected key tree.
type schemaData struct {
	sections   []SectionDef
	fields     map[string]*FieldDef // full path -> field metadata
	fieldOrder []*FieldDef
	tree       *schemaNode
}

type schemaNodeKind int

const (
	schemaStruct schemaNodeKind = iota
	schemaLeaf
	schemaArrayStruct
	schemaMap
	schemaArrayLeaf
)

type schemaNode struct {
	kind     schemaNodeKind
	typ      reflect.Type // the Go type the key decodes into
	path     string
	field    *FieldDef
	children map[string]*schemaNode
	order    []string
}

var schema = buildSchema(configSections())

func buildSchema(sections []SectionDef) *schemaData {
	s := &schemaData{
		sections: sections,
		fields:   make(map[string]*FieldDef),
	}
	for i := range s.sections {
		sec := &s.sections[i]
		for j := range sec.Fields {
			f := &sec.Fields[j]
			path := f.fullPath(sec.Path)
			s.fields[path] = f
			s.fieldOrder = append(s.fieldOrder, f)
		}
	}
	s.tree = buildSchemaTree(reflect.TypeOf(Config{}), "", s)
	return s
}

// buildSchemaTree reflects over Config to derive every valid key path. It
// deliberately uses the struct's toml tags, not the schema metadata, so a
// test can catch metadata that is missing or names a key the struct does not
// have.
func buildSchemaTree(t reflect.Type, path string, s *schemaData) *schemaNode {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		n := &schemaNode{kind: schemaStruct, typ: t, path: path, children: make(map[string]*schemaNode)}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			tag := strings.Split(f.Tag.Get("toml"), ",")[0]
			if tag == "" || tag == "-" {
				continue
			}
			childPath := tag
			if path != "" {
				childPath = path + "." + tag
			}
			n.children[tag] = buildSchemaTree(f.Type, childPath, s)
			n.order = append(n.order, tag)
		}
		return n
	case reflect.Slice:
		elem := t.Elem()
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		if elem.Kind() == reflect.Struct {
			n := &schemaNode{kind: schemaArrayStruct, typ: t, path: path, children: make(map[string]*schemaNode)}
			elemNode := buildSchemaTree(elem, path, s)
			n.children = elemNode.children
			n.order = elemNode.order
			return n
		}
		return &schemaNode{kind: schemaArrayLeaf, typ: t, path: path, field: s.fields[path]}
	case reflect.Map:
		return &schemaNode{kind: schemaMap, typ: t, path: path, field: s.fields[path]}
	default:
		return &schemaNode{kind: schemaLeaf, typ: t, path: path, field: s.fields[path]}
	}
}

// RestartSettingsList derives the file-only settings the Settings page names
// as restart-only, in the historical display order.
func (s *schemaData) restartSettings() []string {
	type item struct {
		order int
		path  string
	}
	var items []item
	for _, f := range s.fieldOrder {
		if f.RestartOrder > 0 {
			items = append(items, item{f.RestartOrder, s.pathOf(f)})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].order < items[j].order })
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

func (s *schemaData) pathOf(want *FieldDef) string {
	for path, f := range s.fields {
		if f == want {
			return path
		}
	}
	return ""
}

// leafPaths returns every reflected leaf path, for metadata completeness tests.
func (s *schemaData) leafPaths() []string {
	var out []string
	var walk func(*schemaNode)
	walk = func(n *schemaNode) {
		switch n.kind {
		case schemaStruct, schemaArrayStruct:
			for _, key := range n.order {
				walk(n.children[key])
			}
		default:
			out = append(out, n.path)
		}
	}
	walk(s.tree)
	return out
}

// nodeAt finds the schema node for a dotted path without array indices.
func (s *schemaData) nodeAt(path string) *schemaNode {
	if path == "" {
		return s.tree
	}
	n := s.tree
	for _, part := range strings.Split(path, ".") {
		if n == nil || (n.kind != schemaStruct && n.kind != schemaArrayStruct) {
			return nil
		}
		n = n.children[part]
	}
	return n
}

// fieldDef returns the metadata for a path that may contain [i] indices.
func (s *schemaData) fieldDef(path string) *FieldDef {
	return s.fields[stripIndices(path)]
}

// lookupField finds the metadata of a canonical key path such as
// notifications.webhooks[0].url by stripping indices.
func lookupSchemaField(path string) *FieldDef {
	clean := stripIndices(path)
	return schema.fields[clean]
}

func stripIndices(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] == '[' {
			for i < len(path) && path[i] != ']' {
				i++
			}
			continue
		}
		b.WriteByte(path[i])
	}
	return b.String()
}

// renderDefaultFile returns the commented default configuration for c.
func renderDefaultFile(c Config) string {
	var b strings.Builder
	b.WriteString("# Delta Agent configuration\n\n")
	first := true
	for _, sec := range schema.sections {
		var block strings.Builder
		switch sec.DefaultStyle {
		case "omit":
			continue
		case "example":
			for _, line := range sec.Example {
				block.WriteString(line)
				block.WriteByte('\n')
			}
		default:
			block.WriteString("[")
			block.WriteString(sec.Path)
			block.WriteString("]")
			block.WriteString(sec.HeaderComment)
			block.WriteByte('\n')
			for _, f := range sec.Fields {
				if f.OmitDefault {
					continue
				}
				for _, note := range f.Notes {
					block.WriteString(strings.ReplaceAll(note, "{{all_modules}}", strings.Join(modules.Keys(), ", ")))
					block.WriteByte('\n')
				}
				if f.Commented {
					block.WriteString("# ")
					block.WriteString(f.Key)
					block.WriteString(" = ")
					block.WriteString(f.Default)
					block.WriteString(f.Trailing)
					block.WriteByte('\n')
				} else {
					block.WriteString(f.Key)
					block.WriteString(" = ")
					block.WriteString(renderConfigValue(c, f, sec.Path))
					block.WriteString(f.Trailing)
					block.WriteByte('\n')
				}
				for _, after := range f.After {
					block.WriteString(after)
					block.WriteByte('\n')
				}
			}
		}
		if block.Len() == 0 {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(block.String())
	}
	return b.String()
}

func renderConfigValue(c Config, f FieldDef, section string) string {
	var v any
	if f.Value != nil {
		v = f.Value(c)
	} else if got, ok := lookupConfigValue(c, f.fullPath(section)); ok {
		v = got
	}
	return tomlValue(v)
}

func lookupConfigValue(c Config, path string) (any, bool) {
	v := reflect.ValueOf(c)
	for _, part := range strings.Split(path, ".") {
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil, false
			}
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			return nil, false
		}
		found := false
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if sf.PkgPath != "" {
				continue
			}
			tag := strings.Split(sf.Tag.Get("toml"), ",")[0]
			if tag == part {
				v = v.Field(i)
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.Zero(v.Type().Elem()).Interface(), true
		}
		v = v.Elem()
	}
	if !v.CanInterface() {
		return nil, false
	}
	return v.Interface(), true
}

func tomlValue(v any) string {
	switch x := v.(type) {
	case nil:
		return `""`
	case string:
		return strconv.Quote(x)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case []string:
		return tomlStrings(x)
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, strconv.Quote(k)+" = "+strconv.Quote(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		rv := reflect.ValueOf(v)
		if rv.IsValid() {
			switch rv.Kind() {
			case reflect.Slice:
				if rv.Type().Elem().Kind() == reflect.String {
					out := make([]string, rv.Len())
					for i := 0; i < rv.Len(); i++ {
						out[i] = rv.Index(i).String()
					}
					return tomlStrings(out)
				}
			}
		}
		return fmt.Sprintf("%v", v)
	}
}
