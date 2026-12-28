package container

import (
	"regexp"
	"strconv"
	"strings"
)

// dockerfileImages lists the images a Dockerfile's build pulls from a
// registry: each stage's FROM, and each COPY --from that names an image
// rather than an earlier stage, with the global ARGs and the build's own
// arguments ("NAME=value") put in. It reads the text only and runs
// nothing. A reference that still holds a variable, or is not an image
// reference, is left out: the build resolves it itself, with the engine's
// own login. Heredoc bodies are skipped, so a line in one that reads like
// FROM is not taken for an instruction.
func dockerfileImages(dockerfile []byte, buildArgs []string) []string {
	given := map[string]string{}
	for _, a := range buildArgs {
		if k, v, ok := strings.Cut(a, "="); ok {
			given[k] = v
		}
	}
	// vars are the global ARGs: a build argument overrides the default,
	// and one declared without either is empty, as the builders have it.
	vars := map[string]string{}
	stages := map[string]bool{}
	seen := map[string]bool{}
	var out []string
	add := func(ref string) {
		if strings.EqualFold(ref, "scratch") || stages[strings.ToLower(ref)] || seen[ref] || !ValidImageRef(ref) {
			return
		}
		seen[ref] = true
		out = append(out, ref)
	}
	inStage := false
	for _, ins := range dockerfileInstructions(dockerfile) {
		switch ins.cmd {
		case "ARG":
			if inStage {
				// A stage's ARG is not seen by FROM.
				continue
			}
			for _, w := range shellWords(ins.rest) {
				name, value, hasValue := strings.Cut(w, "=")
				if !envNameRE.MatchString(name) {
					continue
				}
				if v, ok := given[name]; ok {
					vars[name] = v
				} else if hasValue {
					if v, ok := expandArgs(value, vars); ok {
						vars[name] = v
					} else {
						delete(vars, name)
					}
				} else {
					vars[name] = ""
				}
			}
		case "FROM":
			inStage = true
			words := withoutFlags(strings.Fields(ins.rest))
			if len(words) == 0 {
				continue
			}
			if ref, ok := expandArgs(words[0], vars); ok {
				add(ref)
			}
			if len(words) >= 3 && strings.EqualFold(words[1], "as") {
				stages[strings.ToLower(words[2])] = true
			}
		case "COPY":
			for _, w := range strings.Fields(ins.rest) {
				if !strings.HasPrefix(w, "--") {
					break
				}
				from, ok := strings.CutPrefix(w, "--from=")
				if !ok || strings.Contains(from, "$") {
					continue
				}
				if _, err := strconv.Atoi(from); err == nil {
					continue
				}
				add(strings.Trim(from, `"'`))
			}
		}
	}
	return out
}

// instruction is one Dockerfile instruction: its name in upper case and
// the rest of its logical line.
type instruction struct {
	cmd, rest string
}

// escapeDirectiveRE is the escape parser directive.
var escapeDirectiveRE = regexp.MustCompile("^#\\s*(?i:escape)\\s*=\\s*([\\\\`])\\s*$")

// heredocRE finds a heredoc's terminator in an instruction: <<WORD,
// <<-WORD, <<"WORD" or <<'WORD'.
var heredocRE = regexp.MustCompile(`<<(-?)(["']?)([A-Za-z_][A-Za-z0-9_]*)(["']?)`)

// dockerfileInstructions splits a Dockerfile into instructions: lines
// continued with the escape character joined, comments and empty lines
// dropped (also inside a continuation), heredoc bodies skipped.
func dockerfileInstructions(src []byte) []instruction {
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
	escape := `\`
	// Parser directives are comments before anything else.
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "#") {
			break
		}
		if m := escapeDirectiveRE.FindStringSubmatch(l); m != nil {
			escape = m[1]
		}
	}
	type heredoc struct {
		word string
		dash bool
	}
	var out []instruction
	var pending []heredoc
	var cur strings.Builder
	for _, line := range lines {
		if len(pending) > 0 {
			end := line
			if pending[0].dash {
				end = strings.TrimLeft(end, "\t")
			}
			if end == pending[0].word {
				pending = pending[1:]
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if t := strings.TrimRight(line, " \t"); strings.HasSuffix(t, escape) {
			cur.WriteString(strings.TrimSuffix(t, escape))
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(line)
		logical := strings.TrimSpace(cur.String())
		cur.Reset()
		cmd, rest, _ := strings.Cut(logical, " ")
		ins := instruction{cmd: strings.ToUpper(cmd), rest: strings.TrimSpace(rest)}
		out = append(out, ins)
		if ins.cmd == "RUN" || ins.cmd == "COPY" || ins.cmd == "ADD" {
			for _, m := range heredocRE.FindAllStringSubmatch(ins.rest, -1) {
				if m[2] == m[4] {
					pending = append(pending, heredoc{word: m[3], dash: m[1] == "-"})
				}
			}
		}
	}
	return out
}

// withoutFlags drops the leading --flag words of an instruction.
func withoutFlags(words []string) []string {
	for len(words) > 0 && strings.HasPrefix(words[0], "--") {
		words = words[1:]
	}
	return words
}

// shellWords splits an ARG's declarations on blanks, with quotes removed
// and keeping what they enclose together.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	inWord := false
	for _, c := range s {
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(c)
		case c == '"' || c == '\'':
			quote, inWord = c, true
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// expandArgs puts vars into s: $NAME, ${NAME}, ${NAME:-word} and
// ${NAME:+word}. It reports false for a variable that is not declared, or
// a form it does not read.
func expandArgs(s string, vars map[string]string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\\' {
			return "", false
		}
		if c != '$' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		if i < len(s) && s[i] == '{' {
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return "", false
			}
			expr := s[i+1 : i+end]
			i += end + 1
			name, word, op := expr, "", ""
			for _, o := range []string{":-", ":+"} {
				if n, w, ok := strings.Cut(expr, o); ok {
					name, word, op = n, w, o
					break
				}
			}
			if !envNameRE.MatchString(name) || strings.ContainsAny(word, "${}") {
				return "", false
			}
			v, declared := vars[name]
			switch op {
			case ":-":
				if v == "" {
					v = word
				}
			case ":+":
				if v != "" {
					v = word
				}
			default:
				if !declared {
					return "", false
				}
			}
			b.WriteString(v)
			continue
		}
		j := i
		for j < len(s) && (s[j] == '_' || ('a' <= s[j] && s[j] <= 'z') || ('A' <= s[j] && s[j] <= 'Z') || (j > i && '0' <= s[j] && s[j] <= '9')) {
			j++
		}
		v, declared := vars[s[i:j]]
		if j == i || !declared {
			return "", false
		}
		b.WriteString(v)
		i = j
	}
	return b.String(), true
}
