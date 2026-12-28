package modelcatalog

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// What a model choice says about the model it would run, for a block.
//
// Identify and Derive place a model in a family only when nothing is in
// doubt, since a run is started with the answer. A block reads the other way:
// it has to recognise the model however a platform spells it, or it would be
// lifted by another spelling. So Read knows the CLI's aliases, provider
// prefixes, dated ids and context suffixes, and says when the choice does
// not tell which version would run.

// Reading is what a stored choice says about the model it would run.
type Reading struct {
	// ID is the one version it names, spelled the same on every platform:
	// without a provider prefix, a context suffix ("[1m]") or a date. Empty
	// when the choice leaves the version open: a family, an alias or nothing.
	ID string
	// Families are the families it runs a model of, when the choice itself
	// says so. opusplan has two. Empty is unknown, unless In says otherwise.
	Families []string
}

// aliasPlan is Claude Code's alias that plans on Opus and works on Sonnet.
const aliasPlan = "opusplan"

// openAliases are Claude Code's aliases for whatever model the account's
// plan or the CLI prefers: they say nothing about the family.
var openAliases = []string{"default", "best"}

// claudeIDRE finds a Claude model in an id, also behind a cloud provider's
// prefix (us.anthropic.claude-…) and with a date or revision after it. The
// version is one or two short numbers, with a dash or a dot between.
var claudeIDRE = regexp.MustCompile(`(?:^|[./])claude-([a-z]+)-([0-9]{1,3})(?:[-.]([0-9]{1,3}))?(?:$|[^0-9a-z.])`)

// claudeOldRE is the order Claude ids had before version 4
// (claude-3-5-sonnet-20241022).
var claudeOldRE = regexp.MustCompile(`(?:^|[./])claude-([0-9]{1,3})(?:[-.]([0-9]{1,3}))?-([a-z]+)`)

// openAIVariantRE is a line of OpenAI's in another way of running it
// (gpt-6.2-sol-fast). Such an id is a model of its own to choose, and a model of
// the line to block.
var openAIVariantRE = regexp.MustCompile(`^gpt-[0-9]{1,3}(?:\.[0-9]{1,3})?-([a-z]+)(?:-|$)`)

// Read reads a stored model choice: an exact id, an alias or a family, with
// or without a provider prefix. Empty means the CLI's own default, of which
// nothing is known.
func (c *Catalog) Read(choice string) Reading {
	choice = strings.TrimSpace(choice)
	if f, ok := ParseChoice(choice); ok {
		return Reading{Families: []string{f.Family}}
	}
	id, _, _ := strings.Cut(strings.ToLower(choice), "[")
	if family, version, ok := claudeVersion(id); ok {
		return Reading{ID: family + "-" + strings.ReplaceAll(version, ".", "-"), Families: []string{family}}
	}
	id = id[strings.LastIndex(id, "/")+1:]
	switch {
	case id == "", slices.Contains(openAliases, id):
		return Reading{}
	case id == aliasPlan:
		return Reading{Families: []string{"claude-opus", "claude-sonnet"}}
	}
	for _, m := range c.claude {
		if m.Family == "claude-"+id || m.Family == id {
			return Reading{Families: []string{m.Family}}
		}
	}
	if m := openAIVariantRE.FindStringSubmatch(id); m != nil && slices.Contains(openAILines, m[1]) {
		return Reading{ID: id, Families: []string{"gpt-" + m[1]}}
	}
	return Reading{ID: id}
}

// claudeVersion reads the family and version a Claude id names. A minor
// version of zero is left out: claude-opus-4-0 is claude-opus-4.
func claudeVersion(id string) (family, version string, ok bool) {
	line, major, minor := "", "", ""
	if m := claudeIDRE.FindStringSubmatch(id); m != nil {
		line, major, minor = m[1], m[2], m[3]
	} else if m := claudeOldRE.FindStringSubmatch(id); m != nil {
		line, major, minor = m[3], m[1], m[2]
	} else {
		return "", "", false
	}
	if strings.Trim(minor, "0") == "" {
		return "claude-" + line, major, true
	}
	return "claude-" + line, major + "." + minor, true
}

// In reports whether the choice runs a model of family. A model whose family
// only its provider's list reports is recognised by its id: glm-5.4 is glm's,
// and glm-5.4-flash is not.
func (r Reading) In(family string) bool {
	if slices.Contains(r.Families, family) {
		return true
	}
	if r.ID == "" || len(r.Families) > 0 {
		return false
	}
	for _, prefix := range ownedPrefixes {
		if strings.HasPrefix(r.ID, prefix) {
			return false
		}
	}
	_, ok := versionOf(r.ID, family)
	return ok
}

// OutsideClaudeLine reports that choice certainly runs no model of Claude's
// line ("opus"). It is false when the catalogue does not know the line, or
// when the choice does not say its line or names one the catalogue does not
// know.
func (c *Catalog) OutsideClaudeLine(choice, line string) bool {
	known := func(family string) bool {
		return slices.ContainsFunc(c.claude, func(m Model) bool { return m.Family == family })
	}
	family := "claude-" + line
	if !known(family) {
		return false
	}
	families := c.Read(choice).Families
	for _, f := range families {
		if f == family || !known(f) {
			return false
		}
	}
	return len(families) > 0
}

// ValidFamily reports whether key is written as a family's key is.
func ValidFamily(key string) bool { return len(key) <= maxChoice && familyRE.MatchString(key) }

// NameKey is a name as people write it, in the form an id has: "Claude Opus
// 5.6" and "claude-opus-5-6" are both claude-opus-5-6. It only compares two
// names; it does not say that a model exists.
func NameKey(name string) string {
	return strings.Join(nameWords(name), "-")
}

// FamilyKey is NameKey without the words that ask for the newest version,
// which a family means anyway: "the latest Opus" is opus.
func FamilyKey(name string) string {
	return strings.Join(slices.DeleteFunc(nameWords(name), func(w string) bool {
		return w == "the" || w == "newest" || w == "latest"
	}), "-")
}

func nameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
