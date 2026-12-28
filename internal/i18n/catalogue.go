package i18n

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Entry is one entry of the panel's source catalogue (FormatJS JSON).
type Entry struct {
	DefaultMessage string `json:"defaultMessage"`
	Description    string `json:"description,omitempty"`
}

// ReadCatalogue reads a catalogue: web/src/i18n/messages/en.json.
func ReadCatalogue(path string) (map[string]Entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]Entry
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// EncodeCatalogue writes entries the way the catalogue is kept: sorted by
// key, two-space indent, no HTML escaping, a final newline (what
// JSON.stringify(…, null, 2) writes).
func EncodeCatalogue(entries map[string]Entry) ([]byte, error) {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, k := range keys {
		key, err := marshal(k)
		if err != nil {
			return nil, err
		}
		e := entries[k]
		msg, err := marshal(e.DefaultMessage)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "  %s: {\n    \"defaultMessage\": %s", key, msg)
		if e.Description != "" {
			desc, err := marshal(e.Description)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, ",\n    \"description\": %s", desc)
		}
		b.WriteString("\n  }")
		if i < len(keys)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

func marshal(s string) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// CatalogueDiff compares the server's messages with a catalogue's server.*
// entries. It returns what differs, one line each, and the catalogue with
// its server.* entries replaced by the server's.
func CatalogueDiff(entries map[string]Entry, messages []Message) ([]string, map[string]Entry) {
	var diffs []string
	want := make(map[string]Entry, len(messages))
	for _, m := range messages {
		want[m.key] = Entry{DefaultMessage: m.english, Description: m.note}
	}
	updated := make(map[string]Entry, len(entries)+len(want))
	for k, e := range entries {
		if !strings.HasPrefix(k, Prefix) {
			updated[k] = e
			continue
		}
		if _, ok := want[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s is in the catalogue but the server defines no such message", k))
		}
	}
	for k, w := range want {
		updated[k] = w
		have, ok := entries[k]
		switch {
		case !ok:
			diffs = append(diffs, fmt.Sprintf("%s is missing from the catalogue", k))
		case have.DefaultMessage != w.DefaultMessage:
			diffs = append(diffs, fmt.Sprintf("%s: the catalogue says %q, the server %q", k, have.DefaultMessage, w.DefaultMessage))
		case have.Description != w.Description:
			diffs = append(diffs, fmt.Sprintf("%s: the catalogue's description differs from the server's note", k))
		}
	}
	sort.Strings(diffs)
	return diffs, updated
}
