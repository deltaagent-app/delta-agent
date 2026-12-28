package connectors

import "regexp"

// ExampleValues fills every field of m with a made-up value that passes the
// field's checks: toggles on, the last option of a select, a URL, and text
// that matches the field's pattern. Tests use it to render and create a
// connection from every method of the catalogue.
func ExampleValues(m Method) map[string]string {
	out := map[string]string{}
	for _, f := range m.Fields {
		switch {
		case f.Type == FieldToggle:
			out[f.Key] = "true"
		case f.Type == FieldSelect && len(f.Options) > 0:
			out[f.Key] = f.Options[len(f.Options)-1].Value
		case f.Type == FieldURL:
			out[f.Key] = "https://example.test:8443/"
		case f.Pattern != "":
			out[f.Key] = exampleFor(f)
		default:
			out[f.Key] = "example-" + f.Key
		}
	}
	return out
}

func exampleFor(f Field) string {
	re, err := regexp.Compile(f.Pattern)
	if err != nil {
		return f.Placeholder
	}
	for _, candidate := range []string{
		f.Default, f.Placeholder, "example.test", "0123456789abcdef0123456789abcdef",
		"eu-west-1", "abcdefghijklmnopqrst", "test_example", "xoxb-example",
	} {
		if candidate != "" && re.MatchString(candidate) {
			return candidate
		}
	}
	return f.Placeholder
}
