package modelcatalog

import (
	"regexp"
	"strings"
)

// A stored model choice is an exact model id, an alias the agent's CLI
// understands, or a family. A family is written <family>,newest, behind the
// same provider prefix its models have: claude-opus,newest or
// opencode-go/glm,newest. No model id holds a comma (the orchestrator's
// agentModelRE refuses one), so neither can be read as the other, and an
// alias such as opus stays the alias it was.

// newestSuffix marks a family choice.
const newestSuffix = ",newest"

// maxChoice bounds a stored choice, as a model id is.
const maxChoice = 160

var (
	familyRE   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	providerRE = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
)

// Choice is a family whose newest version is wanted.
type Choice struct {
	// Provider is the model's provider prefix ("opencode-go"), empty for the
	// platform's own models.
	Provider string
	// Family is the family's key (Model.Family).
	Family string
}

// String is the choice as it is stored.
func (c Choice) String() string {
	if c.Provider != "" {
		return c.Provider + "/" + c.Family + newestSuffix
	}
	return c.Family + newestSuffix
}

// ParseChoice reads a stored family choice. ok is false for a model id, an
// alias and anything malformed.
func ParseChoice(s string) (c Choice, ok bool) {
	if len(s) > maxChoice {
		return Choice{}, false
	}
	family, found := strings.CutSuffix(s, newestSuffix)
	if !found {
		return Choice{}, false
	}
	if provider, rest, split := strings.Cut(family, "/"); split {
		if !providerRE.MatchString(provider) {
			return Choice{}, false
		}
		c.Provider, family = provider, rest
	}
	if !familyRE.MatchString(family) {
		return Choice{}, false
	}
	c.Family = family
	return c, true
}

// IsFamily reports a stored family choice.
func IsFamily(s string) bool {
	_, ok := ParseChoice(s)
	return ok
}

// Unresolved reports a value that must not reach an agent's CLI: a family
// choice, or a broken one.
func Unresolved(s string) bool { return strings.Contains(s, ",") }

// brandWords are the spellings a family's key does not show. The web app
// has the same list (web/src/lib/modelChoice.ts); testdata/labels.json holds
// both to it.
var brandWords = map[string]string{
	"deepseek": "DeepSeek",
	"glm":      "GLM",
	"gpt":      "GPT",
	"longcat":  "LongCat",
	"mimo":     "MiMo",
	"minimax":  "MiniMax",
}

// FamilyLabel names a family for people: "Opus", "GPT Sol", "GLM Flash".
func FamilyLabel(family string) string {
	words := strings.Split(strings.TrimPrefix(family, "claude-"), "-")
	for i, w := range words {
		if brand, ok := brandWords[w]; ok {
			words[i] = brand
		} else {
			words[i] = titleWord(w)
		}
	}
	return strings.Join(words, " ")
}

// ChoiceLabel names a stored choice for people: "Opus (newest)" for a
// family, and anything else as it is stored.
func ChoiceLabel(s string) string {
	c, ok := ParseChoice(s)
	if !ok {
		return s
	}
	return FamilyLabel(c.Family) + " (newest)"
}

func titleWord(w string) string {
	if w == "" {
		return w
	}
	return strings.ToUpper(w[:1]) + w[1:]
}
