package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

type openAPIParameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
}

type openAPIOperation struct {
	OperationID   string                     `json:"operationId"`
	Summary       string                     `json:"summary"`
	Description   string                     `json:"description"`
	Tags          []string                   `json:"tags"`
	Parameters    []openAPIParameter         `json:"parameters"`
	Responses     map[string]json.RawMessage `json:"responses"`
	Security      *[]map[string][]string     `json:"security"`
	XRequiredRole string                     `json:"x-required-role"`
	XHumanGate    *bool                      `json:"x-human-gate"`
	Deprecated    bool                       `json:"deprecated"`
}

type openAPISecurityScheme struct {
	Type        string `json:"type"`
	Scheme      string `json:"scheme"`
	In          string `json:"in"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type openAPIDocument struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title       string `json:"title"`
		Version     string `json:"version"`
		Description string `json:"description"`
	} `json:"info"`
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers"`
	Tags []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"tags"`
	Security   []map[string][]string                 `json:"security"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas         map[string]json.RawMessage       `json:"schemas"`
		Responses       map[string]json.RawMessage       `json:"responses"`
		SecuritySchemes map[string]openAPISecurityScheme `json:"securitySchemes"`
	} `json:"components"`
}

type openAPIOp struct {
	Path   string
	Method string
	Op     openAPIOperation
}

var openAPIPathParam = regexp.MustCompile(`\{[^}]*\}`)

func loadOpenAPIDoc(t *testing.T) ([]byte, openAPIDocument, any) {
	t.Helper()
	raw, err := openAPIFS.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("internal/api/openapi.json is not valid JSON: %v", err)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("internal/api/openapi.json is not valid JSON: %v", err)
	}
	return raw, doc, root
}

func openAPIMethod(key string) bool {
	switch strings.ToLower(key) {
	case "get", "put", "post", "delete", "options", "head", "patch", "trace":
		return true
	}
	return false
}

func openAPIOps(t *testing.T, doc openAPIDocument) []openAPIOp {
	t.Helper()
	var out []openAPIOp
	for path, item := range doc.Paths {
		var pathParams []openAPIParameter
		if raw, ok := item["parameters"]; ok {
			if err := json.Unmarshal(raw, &pathParams); err != nil {
				t.Fatalf("%s: path-level parameters: %v", path, err)
			}
		}
		for key, raw := range item {
			if !openAPIMethod(key) {
				continue
			}
			var op openAPIOperation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatalf("%s %s: %v", strings.ToUpper(key), path, err)
			}
			if len(pathParams) > 0 {
				op.Parameters = append(append([]openAPIParameter{}, pathParams...), op.Parameters...)
			}
			out = append(out, openAPIOp{Path: path, Method: strings.ToUpper(key), Op: op})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Method < out[j].Method
	})
	return out
}

func resolveOpenAPIRef(root any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	cur := root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[key]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(key)
			if err != nil || idx < 0 || idx >= len(v) {
				return nil, false
			}
			cur = v[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func openAPISuccessStatus(code string) bool {
	// 101 is the successful upgrade on GET /api/runner/connect.
	if code == "101" {
		return true
	}
	if len(code) != 3 || (code[0] != '2' && code[0] != '3') {
		return false
	}
	for _, c := range code[1:] {
		if (c < '0' || c > '9') && c != 'X' && c != 'x' {
			return false
		}
	}
	return true
}

func openAPITemplateParams(t *testing.T, path string) []string {
	t.Helper()
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		t.Errorf("OpenAPI path %q is not an absolute path without a query", path)
	}
	if strings.ContainsAny(openAPIPathParam.ReplaceAllString(path, ""), "{}") {
		t.Errorf("OpenAPI path %q has unbalanced template braces", path)
	}
	var names []string
	seen := map[string]bool{}
	for _, match := range openAPIPathParam.FindAllStringSubmatch(path, -1) {
		name := strings.TrimSpace(strings.Trim(match[0], "{}"))
		if name == "" {
			t.Errorf("OpenAPI path %q has an empty path parameter", path)
			continue
		}
		if seen[name] {
			t.Errorf("OpenAPI path %q repeats path parameter {%s}", path, name)
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

func TestOpenAPISpecIsStructurallyValid(t *testing.T) {
	_, doc, root := loadOpenAPIDoc(t)

	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi = %q, want 3.1.0", doc.OpenAPI)
	}
	if doc.Info.Title == "" {
		t.Error("info.title is empty")
	}
	major, _, ok := strings.Cut(doc.Info.Version, ".")
	if !ok || major != strconv.Itoa(apiMajorVersion) {
		t.Errorf("info.version = %q, want major %d", doc.Info.Version, apiMajorVersion)
	}
	desc := strings.ToLower(doc.Info.Description)
	if !strings.Contains(desc, "versioning and compatibility") || !strings.Contains(desc, "additive") {
		t.Error("info.description must state the versioning and compatibility policy")
	}
	if len(doc.Servers) == 0 {
		t.Error("servers is empty")
	}
	for _, s := range doc.Servers {
		if s.URL == "" {
			t.Error("a server entry has an empty url")
		}
	}
	if len(doc.Paths) == 0 {
		t.Error("paths is empty")
	}
	if len(doc.Components.Schemas) == 0 {
		t.Error("components.schemas is empty")
	}

	wantSchemes := []string{"bearerToken", "platformToken", "operatorSession", "sessionCookie", "triggerSecret", "triggerBearer", "runnerToken"}
	for _, name := range wantSchemes {
		scheme, ok := doc.Components.SecuritySchemes[name]
		if !ok {
			t.Errorf("components.securitySchemes.%s is missing", name)
			continue
		}
		if scheme.Description == "" {
			t.Errorf("security scheme %s has no description", name)
		}
		switch scheme.Type {
		case "http":
			if scheme.Scheme == "" {
				t.Errorf("http security scheme %s has no scheme", name)
			}
		case "apiKey":
			if scheme.In == "" || scheme.Name == "" {
				t.Errorf("apiKey security scheme %s needs in and name", name)
			}
		default:
			t.Errorf("security scheme %s has type %q", name, scheme.Type)
		}
	}
	if len(doc.Security) == 0 {
		t.Error("top-level security is empty")
	}
	for _, req := range doc.Security {
		if len(req) == 0 {
			t.Error("a top-level security requirement is empty")
		}
		for name := range req {
			if _, ok := doc.Components.SecuritySchemes[name]; !ok {
				t.Errorf("top-level security references unknown scheme %q", name)
			}
		}
	}

	// Every $ref points inside this document and resolves.
	refs := 0
	var walk func(any, string)
	walk = func(v any, at string) {
		switch x := v.(type) {
		case map[string]any:
			if raw, ok := x["$ref"]; ok {
				ref, ok := raw.(string)
				if !ok {
					t.Errorf("%s: $ref is not a string", at)
				} else {
					refs++
					if !strings.HasPrefix(ref, "#/") {
						t.Errorf("%s: $ref %q is not local; the document must be self-contained", at, ref)
					} else if _, ok := resolveOpenAPIRef(root, ref); !ok {
						t.Errorf("%s: $ref %q does not resolve", at, ref)
					}
				}
			}
			for k, child := range x {
				walk(child, at+"/"+k)
			}
		case []any:
			for i, child := range x {
				walk(child, at+"/"+strconv.Itoa(i))
			}
		}
	}
	walk(root, "#")
	if refs == 0 {
		t.Error("the OpenAPI document contains no $ref links to components")
	}

	tagDescriptions := map[string]string{}
	for _, tag := range doc.Tags {
		if tag.Name == "" {
			t.Error("a tag has an empty name")
			continue
		}
		if tag.Description == "" {
			t.Errorf("tag %q has no description", tag.Name)
		}
		if _, dup := tagDescriptions[tag.Name]; dup {
			t.Errorf("tag %q is declared twice", tag.Name)
		}
		tagDescriptions[tag.Name] = tag.Description
	}

	ops := openAPIOps(t, doc)
	if len(ops) == 0 {
		t.Fatal("the OpenAPI document has no operations")
	}
	usedTags := map[string]bool{}
	seenIDs := map[string]string{}
	for _, entry := range ops {
		where := entry.Method + " " + entry.Path
		op := entry.Op

		if op.OperationID == "" {
			t.Errorf("%s has no operationId", where)
		} else if prev, dup := seenIDs[op.OperationID]; dup {
			t.Errorf("%s repeats operationId %q from %s", where, op.OperationID, prev)
		} else {
			seenIDs[op.OperationID] = where
		}
		if op.Summary == "" {
			t.Errorf("%s has no summary", where)
		}
		if op.XRequiredRole == "" {
			t.Errorf("%s has no x-required-role", where)
		}
		if op.XHumanGate == nil {
			t.Errorf("%s has no x-human-gate", where)
		}
		if len(op.Tags) == 0 {
			t.Errorf("%s has no tags", where)
		}
		for _, tag := range op.Tags {
			if _, ok := tagDescriptions[tag]; !ok {
				t.Errorf("%s uses undeclared tag %q", where, tag)
			}
			usedTags[tag] = true
		}

		if len(op.Responses) == 0 {
			t.Errorf("%s has no responses", where)
		}
		success := false
		for code := range op.Responses {
			if openAPISuccessStatus(code) {
				success = true
			}
		}
		// The turn tools offer no server stream: GET is documented as refused.
		// So is every deprecated operation, kept to say what to use instead.
		// So do the connections of a sandboxed task.
		if !success && !op.Deprecated && where != "GET "+orchestrator.TurnToolsPath && where != "GET /api/tasks/{id}/mcp/{connection}" {
			t.Errorf("%s has no success response", where)
		}

		seenParams := map[string]bool{}
		declaredPath := map[string]bool{}
		for _, p := range op.Parameters {
			if p.Name == "" {
				t.Errorf("%s has a parameter with an empty name", where)
				continue
			}
			switch p.In {
			case "path", "query", "header", "cookie":
			default:
				t.Errorf("%s parameter %q has invalid in=%q", where, p.Name, p.In)
			}
			key := p.In + "\x00" + p.Name
			if seenParams[key] {
				t.Errorf("%s declares parameter %s %q twice", where, p.In, p.Name)
			}
			seenParams[key] = true
			if p.In == "path" {
				if !p.Required {
					t.Errorf("%s path parameter %q is not required", where, p.Name)
				}
				declaredPath[p.Name] = true
			}
		}
		template := map[string]bool{}
		for _, name := range openAPITemplateParams(t, entry.Path) {
			template[name] = true
		}
		for name := range template {
			if !declaredPath[name] {
				t.Errorf("%s does not declare path parameter {%s}", where, name)
			}
		}
		for name := range declaredPath {
			if !template[name] {
				t.Errorf("%s declares path parameter {%s} that is not in the path template", where, name)
			}
		}

		if op.Security != nil {
			for _, req := range *op.Security {
				for scheme, scopes := range req {
					if _, ok := doc.Components.SecuritySchemes[scheme]; !ok {
						t.Errorf("%s security references unknown scheme %q", where, scheme)
					}
					if len(scopes) != 0 {
						t.Errorf("%s security scheme %q carries scopes %v that it does not define", where, scheme, scopes)
					}
				}
			}
		}
	}
	for name := range tagDescriptions {
		if !usedTags[name] {
			t.Errorf("tag %q is declared but no operation uses it", name)
		}
	}
}

// TestOpenAPIEveryRouteDocumented fails when a route registered in server.go
// is missing from internal/api/openapi.json, when the spec documents a route
// that no longer exists, or when its role, human gate or public/trigger/runner
// security no longer matches the server's helpers.
func TestOpenAPIEveryRouteDocumented(t *testing.T) {
	_, doc, _ := loadOpenAPIDoc(t)
	ops := openAPIOps(t, doc)

	type routeKey struct{ method, path string }
	documented := map[routeKey]openAPIOp{}
	documentedPath := map[routeKey]string{}
	for _, entry := range ops {
		path := openAPIPathParam.ReplaceAllString(entry.Path, "x")
		if !strings.HasPrefix(path, "/api/") {
			t.Errorf("%s %s is outside /api/", entry.Method, entry.Path)
		}
		key := routeKey{entry.Method, path}
		if prev, dup := documentedPath[key]; dup {
			t.Errorf("OpenAPI paths %q and %q both document %s %s", prev, entry.Path, entry.Method, path)
			continue
		}
		documentedPath[key] = entry.Path
		documented[key] = entry
	}

	registered := map[routeKey]bool{}
	for _, route := range registeredRoutes(t) {
		method, path := route[0], route[1]
		key := routeKey{method, path}
		if registered[key] {
			t.Errorf("route %s %s is registered twice in server.go", method, path)
			continue
		}
		registered[key] = true
		if _, ok := documented[key]; !ok {
			t.Errorf("route %s %s is registered in server.go but missing from internal/api/openapi.json", method, path)
		}
	}
	for key, entry := range documented {
		if !registered[key] {
			t.Errorf("%s %s is documented in internal/api/openapi.json but not registered in server.go", entry.Method, entry.Path)
		}
	}

	for _, entry := range ops {
		path := openAPIPathParam.ReplaceAllString(entry.Path, "x")
		where := entry.Method + " " + entry.Path
		op := entry.Op

		if want := requiredRole(entry.Method, path); op.XRequiredRole != want {
			t.Errorf("%s x-required-role = %q, want %q from roles.go", where, op.XRequiredRole, want)
		}
		gate := false
		if op.XHumanGate != nil {
			gate = *op.XHumanGate
		}
		if want := humanGate(entry.Method, path); gate != want {
			t.Errorf("%s x-human-gate = %v, want %v from caller.go", where, gate, want)
		}

		public := publicAPIPath(path)
		trigger := triggerFireRequest(entry.Method, path)
		runner := runnerConnectRequest(entry.Method, path)
		switch {
		case turnToolsRequest(path):
			if op.Security == nil || len(*op.Security) != 1 || len((*op.Security)[0]) != 1 {
				t.Errorf("%s turn tools must require only turnToken", where)
			} else if _, ok := (*op.Security)[0]["turnToken"]; !ok {
				t.Errorf("%s turn tools security = %v, want turnToken", where, *op.Security)
			}
		case public:
			if op.Security == nil || len(*op.Security) != 0 {
				t.Errorf("%s is public (publicAPIPath) and must set security: []", where)
			}
		case trigger:
			if op.Security == nil {
				t.Errorf("%s is a trigger fire route and must set its security", where)
				continue
			}
			schemes := map[string]bool{}
			for _, req := range *op.Security {
				if len(req) != 1 {
					t.Errorf("%s trigger fire security requirement has %d schemes, want 1", where, len(req))
				}
				for scheme := range req {
					schemes[scheme] = true
				}
			}
			if len(schemes) != 2 || !schemes["triggerSecret"] || !schemes["triggerBearer"] {
				t.Errorf("%s trigger fire security = %v, want triggerSecret or triggerBearer", where, schemes)
			}
		case runner:
			if op.Security == nil || len(*op.Security) != 1 || len((*op.Security)[0]) != 1 {
				t.Errorf("%s runner connect must require only runnerToken", where)
			} else if _, ok := (*op.Security)[0]["runnerToken"]; !ok {
				t.Errorf("%s runner connect security = %v, want runnerToken", where, *op.Security)
			}
		default:
			if op.Security != nil {
				t.Errorf("%s must inherit top-level security (got explicit security %v)", where, *op.Security)
			}
		}
	}
}

// TestOpenAPIEndpointsServed checks that the spec and its browsable reference
// are public even when auth is required, match the embedded files, carry the
// API version header, and that the reference stays self-contained.
func TestOpenAPIEndpointsServed(t *testing.T) {
	spec, err := openAPIFS.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	docs, err := openAPIFS.ReadFile("openapi_docs.html")
	if err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newPhase4Server(t, Options{Token: "openapi-test-token"}, nil)
	version := strconv.Itoa(apiMajorVersion)

	for _, tc := range []struct {
		name        string
		path        string
		contentType string
		want        []byte
	}{
		{"spec", "/api/openapi.json", "application/json", spec},
		{"docs", "/api/docs", "text/html", docs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, header, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+tc.path, nil, nil)
			if code != http.StatusOK {
				t.Fatalf("GET %s without a credential = %d %s, want public 200", tc.path, code, raw)
			}
			if !strings.HasPrefix(header.Get("Content-Type"), tc.contentType) {
				t.Errorf("Content-Type = %q, want %s", header.Get("Content-Type"), tc.contentType)
			}
			if !bytes.Equal(raw, tc.want) {
				t.Errorf("GET %s does not serve the embedded file", tc.path)
			}
			if got := header.Get("X-API-Version"); got != version {
				t.Errorf("X-API-Version = %q, want %q", got, version)
			}
			if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := header.Get("Cache-Control"); got != "no-cache" {
				t.Errorf("Cache-Control = %q, want no-cache", got)
			}
		})
	}

	// The reference links to the spec and loads nothing from another origin.
	_, docsHeader, docsRaw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/docs", nil, nil)
	if csp := docsHeader.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "connect-src 'self'") {
		t.Errorf("docs Content-Security-Policy = %q, want no external sources and same-origin fetches", csp)
	}
	if !bytes.Contains(docsRaw, []byte("/api/openapi.json")) {
		t.Error("docs page does not reference /api/openapi.json")
	}
	if bytes.Contains(docsRaw, []byte("http://")) || bytes.Contains(docsRaw, []byte("https://")) {
		t.Error("docs page references an external origin; it must be self-contained")
	}

	// Guarded and error responses from /api routes carry the version too.
	code, header, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/dashboard", nil, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/dashboard = %d %s, want 401", code, raw)
	}
	if got := header.Get("X-API-Version"); got != version {
		t.Errorf("401 X-API-Version = %q, want %q", got, version)
	}
	if code, header, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/health", nil, nil); code != http.StatusOK {
		t.Errorf("public GET /api/health = %d %s, want 200", code, raw)
	} else if got := header.Get("X-API-Version"); got != version {
		t.Errorf("GET /api/health X-API-Version = %q, want %q", got, version)
	}
}
