package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/events"
)

const (
	eventsPkgDir  = "../events"
	browserAPITS  = "../../web/src/lib/api.ts"
	apiContractMD = "../../docs/contracts/api.md"
)

// TestServerEventTypesMatchBrowser keeps SERVER_EVENT_TYPES in
// web/src/lib/api.ts and the SSE "Types:" paragraph in docs/contracts/api.md
// in lockstep with the SSE frames the server sends. The browser list covers
// every events.Type constant plus the stream's own resync; the documented list
// also includes the ready handshake. EventSource delivers a named frame only
// to a listener of that name, and useEventStream registers one per list entry,
// so a type missing from the browser list is dropped silently.
// Mock mode cannot catch that: the mock hands every event straight to its
// listeners, bypassing EventSource's per-name dispatch.
func TestServerEventTypesMatchBrowser(t *testing.T) {
	server := busEventTypes(t)
	server = append(server, EventResync)
	browser := browserEventTypes(t)

	for _, typ := range server {
		if !slices.Contains(browser, typ) {
			t.Errorf("SSE type %q is sent by the server but missing from SERVER_EVENT_TYPES in web/src/lib/api.ts; the browser drops it", typ)
		}
	}
	for _, typ := range browser {
		switch {
		case typ == EventReady:
			t.Errorf("SERVER_EVENT_TYPES lists %q; the browser tracks the connection through EventSource.onopen and never handles that frame", typ)
		case !slices.Contains(server, typ):
			t.Errorf("SERVER_EVENT_TYPES lists %q, which the server never sends; add the events.Type constant or drop the entry", typ)
		}
	}
	if seen := duplicates(browser); len(seen) > 0 {
		t.Errorf("SERVER_EVENT_TYPES repeats %q", seen)
	}

	documented := documentedEventTypes(t)
	documentedServer := append(slices.Clone(server), EventReady)
	for _, typ := range documentedServer {
		if !slices.Contains(documented, typ) {
			t.Errorf("SSE type %q is sent by the server but missing from the Types paragraph in docs/contracts/api.md", typ)
		}
	}
	for _, typ := range documented {
		if !slices.Contains(documentedServer, typ) {
			t.Errorf("docs/contracts/api.md Types paragraph lists %q, which the server never sends; add the event or drop the entry", typ)
		}
	}
	if seen := duplicates(documented); len(seen) > 0 {
		t.Errorf("docs/contracts/api.md Types paragraph repeats %q", seen)
	}
}

// busEventTypes returns the string value of every constant of type Type
// declared in the events package source. It reads the source rather than a
// hand-kept list so a new constant cannot be forgotten here as well.
func busEventTypes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(eventsPkgDir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				typed := isTypeIdent(vs.Type)
				for i, v := range vs.Values {
					// Both `X Type = "x"` and `X = Type("x")` declare a Type.
					if call, ok := v.(*ast.CallExpr); ok && isTypeIdent(call.Fun) && len(call.Args) == 1 {
						v = call.Args[0]
					} else if !typed {
						continue
					}
					lit, ok := v.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s: events.Type constant %s is not a string literal; extend busEventTypes", fset.Position(v.Pos()), vs.Names[i].Name)
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, s)
				}
			}
		}
	}
	// Guard the parser itself: if it ever stops finding constants, the
	// comparison above would pass vacuously.
	if !slices.Contains(out, string(events.TaskUpdated)) || !slices.Contains(out, string(events.SettingsUpdated)) {
		t.Fatalf("busEventTypes found %q; it no longer reads the events.Type constants", out)
	}
	return out
}

func isTypeIdent(e ast.Expr) bool {
	ident, ok := e.(*ast.Ident)
	return ok && ident.Name == "Type"
}

var (
	serverEventTypesRE = regexp.MustCompile(`(?s)export const SERVER_EVENT_TYPES = \[(.*?)\] as const;`)
	tsStringRE         = regexp.MustCompile(`"([^"\\]*)"`)
	documentedTypesRE  = regexp.MustCompile(`(?ms)^Types: (.*?)\nFrames are`)
	inlineEventTypeRE  = regexp.MustCompile("`([a-z][a-z0-9_]*(\\.[a-z0-9_]+)+|ready|resync)`")
)

// browserEventTypes returns the entries of SERVER_EVENT_TYPES in api.ts.
func browserEventTypes(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile(browserAPITS)
	if err != nil {
		t.Fatal(err)
	}
	m := serverEventTypesRE.FindSubmatch(src)
	if m == nil {
		t.Fatalf("%s: no `export const SERVER_EVENT_TYPES = [...] as const;` found; update this test with the new shape", browserAPITS)
	}
	var out []string
	for _, s := range tsStringRE.FindAllSubmatch(m[1], -1) {
		out = append(out, string(s[1]))
	}
	if len(out) == 0 {
		t.Fatalf("%s: SERVER_EVENT_TYPES has no string entries", browserAPITS)
	}
	return out
}

// documentedEventTypes returns the backticked event names in the SSE
// "Types:" paragraph. That paragraph also mentions field names such as
// `task_id` and routes such as `GET /api/settings`, so only dotted event names
// and the two synthetic stream frames match.
func documentedEventTypes(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile(apiContractMD)
	if err != nil {
		t.Fatal(err)
	}
	m := documentedTypesRE.FindSubmatch(src)
	if m == nil {
		t.Fatalf("%s: no SSE Types paragraph ending with `Frames are` found; update this test with the new shape", apiContractMD)
	}
	var out []string
	for _, s := range inlineEventTypeRE.FindAllSubmatch(m[1], -1) {
		out = append(out, string(s[1]))
	}
	if len(out) == 0 {
		t.Fatalf("%s: SSE Types paragraph has no event names", apiContractMD)
	}
	return out
}

func duplicates(list []string) []string {
	seen := map[string]bool{}
	var dup []string
	for _, s := range list {
		if seen[s] {
			dup = append(dup, s)
		}
		seen[s] = true
	}
	return dup
}
