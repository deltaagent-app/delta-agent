package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// CustomCatalog is one file of additional catalogue entries, configured by
// [connections] catalog_file. The JSON holds either {"templates": [...],
// "categories": [...]} or a bare array of templates. A template has the same
// fields as the API's ConnectorTemplate; its texts are English (the built-in
// translations name built-in ids and step numbers only) and any *_msg fields
// or agents it carries are ignored.
type CustomCatalog struct {
	// Categories are extra categories added after the built-in ones, in this
	// order. A template using a category not listed here adds it in template
	// order.
	Categories []string   `json:"categories,omitempty"`
	Templates  []Template `json:"templates"`
}

// ParseCustomCatalog parses and validates the JSON of a custom catalogue
// file. Categories, templates, fields and steps are normalized so the result
// is safe to serve and render like the built-in catalogue.
func ParseCustomCatalog(data []byte) (CustomCatalog, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return CustomCatalog{}, errors.New("the catalogue file is empty")
	}
	var c CustomCatalog
	switch trimmed[0] {
	case '{':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return CustomCatalog{}, fmt.Errorf("parse JSON: %w", err)
		}
		if err := endOfJSON(dec); err != nil {
			return CustomCatalog{}, err
		}
	case '[':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c.Templates); err != nil {
			return CustomCatalog{}, fmt.Errorf("parse JSON: %w", err)
		}
		if err := endOfJSON(dec); err != nil {
			return CustomCatalog{}, err
		}
	default:
		return CustomCatalog{}, errors.New("expected a JSON object with \"templates\" or an array of templates")
	}
	if len(c.Templates) == 0 {
		return CustomCatalog{}, errors.New("the catalogue file has no templates")
	}

	categories := make([]string, 0, len(c.Categories))
	seenCategories := make(map[string]bool, len(c.Categories))
	for _, category := range c.Categories {
		name := strings.TrimSpace(category)
		if name == "" {
			return CustomCatalog{}, errors.New("a category in \"categories\" is empty")
		}
		if seenCategories[name] {
			return CustomCatalog{}, fmt.Errorf("category %q is repeated", name)
		}
		seenCategories[name] = true
		categories = append(categories, name)
	}
	c.Categories = categories

	for i := range c.Templates {
		normalizeCustomTemplate(&c.Templates[i])
	}
	if err := ValidateCustomCatalog(c); err != nil {
		return CustomCatalog{}, err
	}
	return c, nil
}

// ValidateCustomCatalog checks every template of a custom catalogue against
// the built-in rules and rejects an id that repeats a built-in or another
// custom template's id.
func ValidateCustomCatalog(c CustomCatalog) error {
	builtin := make(map[string]bool, len(catalog))
	for _, t := range catalog {
		builtin[t.ID] = true
	}
	seen := make(map[string]bool, len(c.Templates))
	for _, t := range c.Templates {
		if builtin[t.ID] {
			return fmt.Errorf("template id %q is already a built-in service", t.ID)
		}
		if t.ID != "" && seen[t.ID] {
			return fmt.Errorf("template id %q is repeated", t.ID)
		}
		seen[t.ID] = true
		if err := ValidateTemplate(t); err != nil {
			return fmt.Errorf("template %q: %w", t.ID, err)
		}
	}
	return nil
}

func endOfJSON(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// normalizeCustomTemplate removes server-only fields a copied response might
// carry and fills empty lists so the served JSON always has arrays where the
// panel expects them.
func normalizeCustomTemplate(t *Template) {
	t.Category = strings.TrimSpace(t.Category)
	t.CategoryMsg = nil
	t.SummaryMsg = nil
	t.AboutMsg = nil
	for i := range t.Methods {
		m := &t.Methods[i]
		m.LabelMsg = nil
		m.SummaryMsg = nil
		m.NoteMsg = nil
		m.Agents = nil
		if m.Fields == nil {
			m.Fields = []Field{}
		}
		if m.Steps == nil {
			m.Steps = []Step{}
		}
		for j := range m.Fields {
			f := &m.Fields[j]
			f.LabelMsg = nil
			f.HintMsg = nil
			for k := range f.Options {
				f.Options[k].LabelMsg = nil
			}
		}
		for j := range m.Steps {
			m.Steps[j].TextMsg = nil
		}
	}
}
