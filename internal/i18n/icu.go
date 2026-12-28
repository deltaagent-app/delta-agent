package i18n

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// The subset of ICU MessageFormat the server's messages use, read the way
// the panel's intl-messageformat reads it:
//
//	text            literal; '' is one apostrophe
//	{name}          a value
//	{n, plural, =0 {none} one {# run} other {# runs}}
//	{kind, select, claude {Claude Code} other {{kind}}}
//
// A message may not hold a tag (<b>), quoted text (an apostrophe before
// { } < # or |, which the panel's catalogue check refuses too), or another
// argument type (number, date). Within a plural, # is the number.

type nodeKind int

const (
	nodeText nodeKind = iota
	nodeArg
	nodePlural
	nodeSelect
	nodePound
)

type node struct {
	kind    nodeKind
	text    string // nodeText
	name    string // nodeArg, nodePlural, nodeSelect
	options []option
}

type option struct {
	key   string // "=0", "one", "other", or a select keyword
	nodes []node
}

type parser struct {
	src string
	pos int
}

func parse(src string) ([]node, error) {
	p := &parser{src: src}
	nodes, err := p.message(false)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected %q at %d", p.src[p.pos], p.pos)
	}
	return nodes, nil
}

// message reads until the end of the source or an unmatched }.
func (p *parser) message(inPlural bool) ([]node, error) {
	var nodes []node
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			nodes = append(nodes, node{kind: nodeText, text: text.String()})
			text.Reset()
		}
	}
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '}':
			flush()
			return nodes, nil
		case c == '{':
			flush()
			n, err := p.argument(inPlural)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, n)
		case c == '#' && inPlural:
			flush()
			nodes = append(nodes, node{kind: nodePound})
			p.pos++
		case c == '\'':
			if strings.HasPrefix(p.src[p.pos:], "''") {
				text.WriteByte('\'')
				p.pos += 2
				continue
			}
			if p.pos+1 < len(p.src) && strings.ContainsRune("{}<#|", rune(p.src[p.pos+1])) {
				return nil, fmt.Errorf("an apostrophe before %q at %d starts quoted text; write ’", p.src[p.pos+1], p.pos)
			}
			text.WriteByte(c)
			p.pos++
		case c == '<':
			if p.pos+1 < len(p.src) && isTagStart(p.src[p.pos+1]) {
				return nil, fmt.Errorf("a tag at %d: the server's messages hold none", p.pos)
			}
			text.WriteByte(c)
			p.pos++
		default:
			text.WriteByte(c)
			p.pos++
		}
	}
	flush()
	return nodes, nil
}

func isTagStart(c byte) bool {
	return c == '/' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func (p *parser) skipSpace() {
	for p.pos < len(p.src) && strings.ContainsRune(" \t\n\r", rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *parser) ident() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || c == '-' || c == '=' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			p.pos++
			continue
		}
		break
	}
	return p.src[start:p.pos]
}

// argument reads {name}, {name, plural, …} or {name, select, …}; pos is at {.
// A select inside a plural keeps # as the plural's number.
func (p *parser) argument(inPlural bool) (node, error) {
	open := p.pos
	p.pos++
	p.skipSpace()
	name := p.ident()
	if name == "" || strings.HasPrefix(name, "=") {
		return node{}, fmt.Errorf("an argument at %d has no name", open)
	}
	p.skipSpace()
	if p.pos >= len(p.src) {
		return node{}, fmt.Errorf("the argument at %d is not closed", open)
	}
	if p.src[p.pos] == '}' {
		p.pos++
		return node{kind: nodeArg, name: name}, nil
	}
	if p.src[p.pos] != ',' {
		return node{}, fmt.Errorf("unexpected %q in the argument at %d", p.src[p.pos], open)
	}
	p.pos++
	p.skipSpace()
	typ := p.ident()
	var kind nodeKind
	switch typ {
	case "plural":
		kind = nodePlural
	case "select":
		kind = nodeSelect
	default:
		return node{}, fmt.Errorf("argument type %q at %d: only plural and select", typ, open)
	}
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] != ',' {
		return node{}, fmt.Errorf("%s at %d needs its options", typ, open)
	}
	p.pos++
	n := node{kind: kind, name: name}
	seen := map[string]bool{}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			return node{}, fmt.Errorf("the %s at %d is not closed", typ, open)
		}
		if p.src[p.pos] == '}' {
			p.pos++
			break
		}
		key := p.ident()
		if key == "" {
			return node{}, fmt.Errorf("unexpected %q in the %s at %d", p.src[p.pos], typ, open)
		}
		if kind == nodePlural && strings.HasPrefix(key, "=") {
			if _, err := strconv.Atoi(key[1:]); err != nil {
				return node{}, fmt.Errorf("plural option %q at %d is not =<number>", key, open)
			}
		} else if kind == nodePlural && !pluralCategory(key) {
			return node{}, fmt.Errorf("plural option %q at %d: use =N or zero, one, two, few, many, other", key, open)
		}
		if seen[key] {
			return node{}, fmt.Errorf("option %q twice in the %s at %d", key, typ, open)
		}
		seen[key] = true
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != '{' {
			return node{}, fmt.Errorf("option %q at %d needs {…}", key, open)
		}
		p.pos++
		body, err := p.message(kind == nodePlural || inPlural)
		if err != nil {
			return node{}, err
		}
		if p.pos >= len(p.src) || p.src[p.pos] != '}' {
			return node{}, fmt.Errorf("option %q at %d is not closed", key, open)
		}
		p.pos++
		n.options = append(n.options, option{key: key, nodes: body})
	}
	if !seen["other"] {
		return node{}, fmt.Errorf("the %s at %d needs an other option", typ, open)
	}
	return n, nil
}

func pluralCategory(key string) bool {
	switch key {
	case "zero", "one", "two", "few", "many", "other":
		return true
	}
	return false
}

// format writes nodes with args; pound is the number # stands for.
func format(b *strings.Builder, nodes []node, args Args, pound *float64) {
	for _, n := range nodes {
		switch n.kind {
		case nodeText:
			b.WriteString(n.text)
		case nodePound:
			if pound != nil {
				b.WriteString(numberText(*pound))
			} else {
				b.WriteByte('#')
			}
		case nodeArg:
			v, ok := args[n.name]
			if !ok {
				b.WriteString("{" + n.name + "}")
				continue
			}
			b.WriteString(valueText(v))
		case nodePlural:
			num, ok := number(args[n.name])
			if !ok {
				b.WriteString("{" + n.name + "}")
				continue
			}
			format(b, pluralOption(n.options, num), args, &num)
		case nodeSelect:
			key := ""
			if v, ok := args[n.name]; ok {
				key = valueText(v)
			}
			format(b, selectOption(n.options, key), args, pound)
		}
	}
}

// pluralOption picks =N first, then English's category: one for exactly 1.
func pluralOption(options []option, n float64) []node {
	for _, o := range options {
		if strings.HasPrefix(o.key, "=") {
			if want, err := strconv.Atoi(o.key[1:]); err == nil && float64(want) == n {
				return o.nodes
			}
		}
	}
	if n == 1 {
		for _, o := range options {
			if o.key == "one" {
				return o.nodes
			}
		}
	}
	return selectOption(options, "other")
}

func selectOption(options []option, key string) []node {
	var other []node
	for _, o := range options {
		if o.key == key {
			return o.nodes
		}
		if o.key == "other" {
			other = o.nodes
		}
	}
	return other
}

func valueText(v any) string {
	switch x := paramValue(v).(type) {
	case string:
		return x
	case *Msg:
		return Render(x)
	case float32:
		return numberText(float64(x))
	case float64:
		return numberText(x)
	default:
		return fmt.Sprint(x)
	}
}

func numberText(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

// argNames lists the values nodes ask for, sorted.
func argNames(nodes []node) []string {
	set := map[string]bool{}
	var walk func([]node)
	walk = func(ns []node) {
		for _, n := range ns {
			switch n.kind {
			case nodeArg, nodePlural, nodeSelect:
				set[n.name] = true
			}
			for _, o := range n.options {
				walk(o.nodes)
			}
		}
	}
	walk(nodes)
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ErrSyntax wraps a message that does not parse.
var ErrSyntax = errors.New("i18n: message syntax")

// Parse reports whether s is a message the server's catalogue accepts.
func Parse(s string) error {
	if _, err := parse(s); err != nil {
		return fmt.Errorf("%w: %v", ErrSyntax, err)
	}
	return nil
}
