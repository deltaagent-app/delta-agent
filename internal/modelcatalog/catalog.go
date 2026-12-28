// Package modelcatalog knows model families and the order of their versions,
// so a stored model choice can be a family ("Opus, newest version") as well
// as one exact model.
//
// It is the one place on the server that says which family a model belongs
// to and which version is newer. To add a Claude version, add a line to
// claudeModels. OpenAI's versions follow from their ids (openAILines). Other
// providers' models get a family only when their own list reports one that
// the id confirms (Derive). A model of no known family is still selectable by
// its exact id: it is never guessed into a family.
package modelcatalog

import (
	"regexp"
	"strconv"
	"strings"
)

// Model is one known version of a model family.
type Model struct {
	// ID is the exact model id, without a provider prefix.
	ID string
	// Label names the version for people ("Opus 5.6").
	Label string
	// Family is the family's key: the id without its version
	// ("claude-opus", "gpt-sol", "glm"). It is the same on every platform.
	Family string
	// Version is the version within the family ("5.6").
	Version string
}

// Catalog is a set of known models. The zero value knows none.
type Catalog struct {
	claude []Model
	byID   map[string]Model
}

// claudeModels are Claude's versions, in the order the model menus show
// them: the newest of each family first. Claude Code has no command that lists
// its models, so a release is added here, and nowhere else on the server.
var claudeModels = []Model{
	Claude("fable", "5.2"),
	Claude("opus", "5.6"),
	Claude("sonnet", "5.6"),
	Claude("haiku", "5.5"),
	Claude("fable", "5.1"),
	Claude("opus", "5.5"),
	Claude("sonnet", "5.5"),
}

// openAILines are the lines of OpenAI's models whose ids read
// gpt-<version>-<line>, as Codex, OpenCode and OpenCode Go list them. Only
// that exact form is a family's version: gpt-6.2-sol-fast is another way to
// run Sol, and gpt-5.5 has no line.
var openAILines = []string{"astra", "sol", "terra", "luna"}

var openAIRE = regexp.MustCompile(`^gpt-([0-9]{1,3}(?:\.[0-9]{1,3})?)-([a-z]+)$`)

// ownedPrefixes are the id prefixes the catalogue decides alone. A provider's
// own family for such an id is not used: OpenCode files gpt-6.2-sol-fast and
// gpt-5.6 under gpt-sol, and gpt-5.5 under gpt.
var ownedPrefixes = []string{"claude-", "gpt-"}

// Claude is a version of Claude's line ("opus", "5.6").
func Claude(line, version string) Model {
	return Model{
		ID:      "claude-" + line + "-" + strings.ReplaceAll(version, ".", "-"),
		Label:   titleWord(line) + " " + version,
		Family:  "claude-" + line,
		Version: version,
	}
}

// Default is the catalogue this build ships.
func Default() *Catalog { return New(claudeModels...) }

// New is a catalogue that knows these Claude versions; a test adds one.
func New(claude ...Model) *Catalog {
	c := &Catalog{claude: append([]Model(nil), claude...), byID: make(map[string]Model, len(claude))}
	for _, m := range claude {
		c.byID[m.ID] = m
	}
	return c
}

// Claude lists the Claude models in menu order.
func (c *Catalog) Claude() []Model { return append([]Model(nil), c.claude...) }

// Identify returns the family and version of an exact model id, without a
// provider prefix. An alias ("opus"), an id with a suffix ("…[1m]") and a
// version the catalogue does not know are not identified.
func (c *Catalog) Identify(id string) (Model, bool) {
	if m, ok := c.byID[id]; ok {
		return m, true
	}
	if m := openAIRE.FindStringSubmatch(id); m != nil {
		for _, line := range openAILines {
			if m[2] == line {
				return Model{ID: id, Label: "GPT-" + m[1] + " " + titleWord(line), Family: "gpt-" + line, Version: m[1]}, true
			}
		}
	}
	return Model{}, false
}

// Listed is a model as a provider's list reports it.
type Listed struct {
	ID     string
	Name   string
	Family string
	Status string
}

// Derive is Identify for a model of a discovered list. Beyond the ids the
// catalogue knows, it takes the family the list reports, but only when the
// list contradicts itself nowhere: the id without its one version is that
// family, the name says the same version, and the model is not a preview.
// glm-5.4 of family glm is one; glm-5.3-fast of family glm is not (a variant,
// not a version), nor is a model without a version.
func (c *Catalog) Derive(l Listed) (Model, bool) {
	if m, ok := c.Identify(l.ID); ok {
		return m, true
	}
	if !familyRE.MatchString(l.Family) || (l.Status != "" && l.Status != "active") {
		return Model{}, false
	}
	for _, prefix := range ownedPrefixes {
		if strings.HasPrefix(l.ID, prefix) || strings.HasPrefix(l.Family+"-", prefix) {
			return Model{}, false
		}
	}
	version, ok := versionOf(l.ID, l.Family)
	if !ok || !namesVersion(l.Name, version) {
		return Model{}, false
	}
	return Model{ID: l.ID, Label: l.Name, Family: l.Family, Version: version}, true
}

var (
	// segmentRE reads one part of an id between dashes: letters, then a
	// version ("5.4", "v4", "k3.1", "qwen3.8"). A longer number is a date or
	// a size, not a version.
	segmentRE = regexp.MustCompile(`^([a-z]*)([0-9]{1,3}(?:\.[0-9]{1,3}){0,2})$`)
	numberRE  = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)
)

// versionOf finds the one version in id whose removal leaves family.
func versionOf(id, family string) (string, bool) {
	parts := strings.Split(id, "-")
	found := ""
	for i, part := range parts {
		m := segmentRE.FindStringSubmatch(part)
		if m == nil {
			continue
		}
		rest := append(append([]string(nil), parts[:i]...), parts[i+1:]...)
		match := strings.Join(rest, "-") == family
		if m[1] != "" && !match {
			// The letters may belong to the family: qwen3.8-max, minimax-m4.
			kept := append([]string(nil), parts...)
			kept[i] = m[1]
			match = strings.Join(kept, "-") == family
		}
		if !match {
			continue
		}
		if found != "" {
			return "", false
		}
		found = m[2]
	}
	return found, found != ""
}

// namesVersion reports whether name carries version as a whole number.
func namesVersion(name, version string) bool {
	for _, n := range numberRE.FindAllString(name, -1) {
		if n == version {
			return true
		}
	}
	return false
}

// Compare orders two versions: negative when a is older than b. A missing
// part counts as zero, so 6 is older than 6.1.
func Compare(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

// Newest returns the newest version of family among models. Two ids of the
// same version answer the same one every time (the first by id).
func Newest(models []Model, family string) (Model, bool) {
	var best Model
	for _, m := range models {
		if m.Family != family || m.Family == "" {
			continue
		}
		if best.ID == "" {
			best = m
			continue
		}
		if d := Compare(m.Version, best.Version); d > 0 || (d == 0 && m.ID < best.ID) {
			best = m
		}
	}
	return best, best.ID != ""
}
