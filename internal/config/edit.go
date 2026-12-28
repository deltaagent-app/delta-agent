package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Edit is one change to config.toml: Key names a setting by its table path
// and key, such as "server.public_url"; Value is the text as typed. Unset
// removes the key so its default applies again.
type Edit struct {
	Key   string
	Value string
	Unset bool
}

// Set writes edits into the configuration file at path (the default path
// when empty), creating the default file first when there is none. It edits
// lines in place so every comment and every other setting stays as it is,
// then loads the result: when that fails, or any edit is not what the file
// now says, nothing is written. It returns the loaded configuration.
//
// Only settings with a plain value (a string, number, boolean or list of
// strings) can be set; tables of their own are edited by hand.
func Set(path string, edits []Edit) (Config, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return Config{}, err
		}
		path = p
	}
	path = Expand(path)
	if len(edits) == 0 {
		return Load(path)
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		// Load writes the commented default file.
		if _, err := Load(path); err != nil {
			return Config{}, err
		}
	}
	// Edit the file a link points at and keep the link.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return Config{}, err
	}
	text := string(raw)
	if text != "" && !strings.HasSuffix(text, "\n") {
		// A line appended to the last table must not join its last line.
		text += "\n"
	}
	type change struct {
		table []string
		key   string
		line  string // "" when unset
		want  any
	}
	changes := make([]change, 0, len(edits))
	for _, e := range edits {
		table, key, typ, err := settingField(e.Key)
		if err != nil {
			return Config{}, err
		}
		if e.Unset {
			changes = append(changes, change{table: table, key: key})
			continue
		}
		v, err := parseSettingValue(typ, e.Value)
		if err != nil {
			return Config{}, fmt.Errorf("config: %s: %w", e.Key, err)
		}
		line, err := tomlLine(key, v)
		if err != nil {
			return Config{}, fmt.Errorf("config: %s: %w", e.Key, err)
		}
		changes = append(changes, change{table: table, key: key, line: line, want: v})
	}
	for _, c := range changes {
		if text, err = editTable(text, c.table, c.key, c.line); err != nil {
			return Config{}, err
		}
	}
	// Check what the edited file says before replacing the real one.
	var doc map[string]any
	if _, err := toml.Decode(text, &doc); err != nil {
		return Config{}, fmt.Errorf("config: the edited file would not parse (%v); %s is unchanged", err, path)
	}
	for _, c := range changes {
		got, ok := lookupSetting(doc, c.table, c.key)
		if c.line == "" {
			if ok {
				return Config{}, fmt.Errorf("config: %s is set in a way this command cannot edit; change it in %s by hand", strings.Join(append(c.table, c.key), "."), path)
			}
			continue
		}
		if !ok || !sameSetting(got, c.want) {
			return Config{}, fmt.Errorf("config: %s is set in a way this command cannot edit; change it in %s by hand", strings.Join(append(c.table, c.key), "."), path)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return Config{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return Config{}, err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return Config{}, err
	}
	if err := tmp.Close(); err != nil {
		return Config{}, err
	}
	cfg, err := Load(tmp.Name())
	if err != nil {
		return Config{}, fmt.Errorf("%w; %s is unchanged", err, path)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		// A file that cannot be replaced, such as one bind-mounted into a
		// container on its own, is rewritten in place; the content was
		// checked above.
		if werr := os.WriteFile(path, []byte(text), info.Mode().Perm()); werr != nil {
			return Config{}, fmt.Errorf("config: write %s: %w (replacing it: %v)", path, werr, err)
		}
	}
	return cfg, nil
}

// settingField finds the Config field a dotted key names, by its toml tags.
func settingField(dotted string) (table []string, key string, typ reflect.Type, err error) {
	parts := strings.Split(strings.TrimSpace(dotted), ".")
	if len(parts) < 2 {
		return nil, "", nil, fmt.Errorf("config: %q: name a table and a key, such as server.public_url", dotted)
	}
	t := reflect.TypeOf(Config{})
	for i, part := range parts {
		f, ok := fieldByTag(t, part)
		if !ok {
			return nil, "", nil, fmt.Errorf("config: %q is not a setting", dotted)
		}
		ft := f.Type
		if i < len(parts)-1 {
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() != reflect.Struct {
				return nil, "", nil, fmt.Errorf("config: %q is not a setting", dotted)
			}
			t = ft
			continue
		}
		if !plainSetting(ft) {
			return nil, "", nil, fmt.Errorf("config: %q is a table or list of tables; edit it in config.toml by hand", dotted)
		}
		return parts[:len(parts)-1], part, ft, nil
	}
	return nil, "", nil, fmt.Errorf("config: %q is not a setting", dotted)
}

func fieldByTag(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("toml"), ",")[0]
		if tag == name && tag != "" && tag != "-" {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

func plainSetting(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64, reflect.Int32, reflect.Float64:
		return true
	case reflect.Slice:
		return t.Elem().Kind() == reflect.String
	}
	return false
}

// parseSettingValue reads typed text as the field's type. A list is comma
// separated; an empty text is the empty list.
func parseSettingValue(t reflect.Type, s string) (any, error) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s = strings.TrimSpace(s)
	switch t.Kind() {
	case reflect.String:
		return s, nil
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", s)
		}
		return b, nil
	case reflect.Int, reflect.Int64, reflect.Int32:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a whole number", s)
		}
		return n, nil
	case reflect.Float64:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", s)
		}
		return f, nil
	case reflect.Slice:
		out := []string{}
		for _, item := range strings.Split(s, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out, nil
	}
	return nil, errors.New("this setting cannot be set from the command line")
}

// tomlLine encodes `key = value` with the TOML encoder, so strings are
// escaped as TOML escapes them.
func tomlLine(key string, v any) (string, error) {
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(map[string]any{key: v}); err != nil {
		return "", err
	}
	line := strings.TrimRight(b.String(), "\n")
	if strings.Contains(line, "\n") {
		return "", errors.New("the value does not fit on one line")
	}
	return line, nil
}

var (
	tableHeaderRE = regexp.MustCompile(`^\s*\[\s*([^\[\]#]+?)\s*\]\s*(#.*)?$`)
	arrayHeaderRE = regexp.MustCompile(`^\s*\[\[`)
)

// editTable sets (line != "") or removes key in the table. A commented-out
// `# key = …` line in the table, as the default file has, is replaced by the
// setting so it stays where its explanation is.
func editTable(text string, table []string, key, line string) (string, error) {
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	want := strings.Join(table, ".")
	start, end := -1, len(lines)
	for i, l := range lines {
		l = strings.TrimRight(l, "\r\n")
		if arrayHeaderRE.MatchString(l) {
			if start >= 0 {
				end = i
				break
			}
			continue
		}
		if m := tableHeaderRE.FindStringSubmatch(l); m != nil {
			if start >= 0 {
				end = i
				break
			}
			if normalizeTableName(m[1]) == want {
				start = i
			}
		}
	}
	if start < 0 {
		if line == "" {
			return text, nil
		}
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return text + "\n[" + want + "]\n" + line + "\n", nil
	}
	keyRE := regexp.MustCompile(`^(\s*)(?:` + regexp.QuoteMeta(key) + `|"` + regexp.QuoteMeta(key) + `")\s*=(.*)$`)
	commentRE := regexp.MustCompile(`^(\s*)#\s*` + regexp.QuoteMeta(key) + `\s*=(.*)$`)
	found, commented, lastKey := -1, -1, start
	for i := start + 1; i < end; i++ {
		l := strings.TrimRight(lines[i], "\r\n")
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			continue
		}
		if keyRE.MatchString(l) {
			found = i
		} else if commented < 0 && commentRE.MatchString(l) {
			commented = i
		}
		if !strings.HasPrefix(trimmed, "#") {
			lastKey = i
		}
	}
	switch {
	case found >= 0:
		m := keyRE.FindStringSubmatch(strings.TrimRight(lines[found], "\r\n"))
		if valueSpansLines(m[2]) {
			return "", fmt.Errorf("config: %s.%s spans several lines; edit it in config.toml by hand", want, key)
		}
		if line == "" {
			lines = append(lines[:found], lines[found+1:]...)
		} else {
			lines[found] = m[1] + line + trailingComment(m[2]) + "\n"
		}
	case line == "":
	case commented >= 0:
		m := commentRE.FindStringSubmatch(strings.TrimRight(lines[commented], "\r\n"))
		lines[commented] = m[1] + line + trailingComment(m[2]) + "\n"
	default:
		at := lastKey + 1
		lines = append(lines[:at], append([]string{line + "\n"}, lines[at:]...)...)
	}
	return strings.Join(lines, ""), nil
}

func normalizeTableName(name string) string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		parts[i] = strings.Trim(strings.TrimSpace(p), `"`)
	}
	return strings.Join(parts, ".")
}

// valueSpansLines reports a value that opens a multi-line string or array on
// its key's line without closing it there.
func valueSpansLines(v string) bool {
	v = strings.TrimSpace(v)
	for _, q := range []string{`"""`, `'''`} {
		if strings.HasPrefix(v, q) {
			return !strings.Contains(v[3:], q)
		}
	}
	if strings.HasPrefix(v, "[") {
		value, _ := splitValue(v)
		return value == ""
	}
	return false
}

// trailingComment returns the `  # …` after a simple value, with the spacing
// before it, or "".
func trailingComment(v string) string {
	value, rest := splitValue(v)
	if value == "" {
		return ""
	}
	if trimmed := strings.TrimLeft(rest, " \t"); strings.HasPrefix(trimmed, "#") {
		pad := rest[:len(rest)-len(trimmed)]
		if pad == "" {
			pad = " "
		}
		return pad + trimmed
	}
	return ""
}

// splitValue splits the text after `=` into a single-line value and what
// follows it. A value it cannot read gives "".
func splitValue(v string) (value, rest string) {
	s := strings.TrimLeft(v, " \t")
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '"':
		for i := 1; i < len(s); i++ {
			switch s[i] {
			case '\\':
				i++
			case '"':
				return s[:i+1], s[i+1:]
			}
		}
		return "", ""
	case '\'':
		if i := strings.IndexByte(s[1:], '\''); i >= 0 {
			return s[:i+2], s[i+2:]
		}
		return "", ""
	case '[':
		depth, inStr := 0, byte(0)
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch {
			case inStr == '"' && c == '\\':
				i++
			case inStr != 0:
				if c == inStr {
					inStr = 0
				}
			case c == '"' || c == '\'':
				inStr = c
			case c == '[':
				depth++
			case c == ']':
				depth--
				if depth == 0 {
					return s[:i+1], s[i+1:]
				}
			case c == '#':
				return "", ""
			}
		}
		return "", ""
	}
	if i := strings.IndexAny(s, " \t#"); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

func lookupSetting(doc map[string]any, table []string, key string) (any, bool) {
	cur := doc
	for _, t := range table {
		next, ok := cur[t].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}
	v, ok := cur[key]
	return v, ok
}

// sameSetting compares a decoded TOML value with the value that was set.
func sameSetting(got, want any) bool {
	if list, ok := want.([]string); ok {
		items, ok := got.([]any)
		if !ok || len(items) != len(list) {
			return false
		}
		for i, item := range items {
			if s, ok := item.(string); !ok || s != list[i] {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(got, want)
}
