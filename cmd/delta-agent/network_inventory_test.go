package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every production network site belongs to a row of docs/privacy.md.
// Count individual constructors and calls, not just imports: adding another
// client to a file that already has one must also force a review.
var networkSites = map[string]string{
	"cmd/delta-agent/doctor_checks.go":               "Runtime cmd.--remote",
	"internal/worktree/clone.go":                     "Git cmd.clone",
	"internal/webread/webread.go":                    "Research Do LookupNetIP http.Client http.NewRequestWithContext http.Transport net.DefaultResolver",
	"internal/worktree/pr.go":                        "Requests cmd.push",
	"internal/worktree/pull.go":                      "Git cmd.fetch",
	"internal/worktree/push.go":                      "Git cmd.fetch cmd.ls-remote",
	"internal/skillrepo/skillrepo.go":                "Skills cmd.clone cmd.fetch",
	"internal/pack/fetch.go":                         "Packs cmd.clone cmd.fetch",
	"cmd/delta-agent/doctor_install.go":              "Doctor Do http.Client http.NewRequestWithContext http.Transport",
	"cmd/delta-agent/main.go":                        "Pricing http.Client",
	"cmd/delta-agent/client.go":                      "Controls Do http.Client http.Client http.Client http.Client http.NewRequestWithContext",
	"cmd/delta-agent/pause.go":                       "Controls http.Client",
	"internal/agentproc/agentproc.go":                "OpenCode Do http.Client http.NewRequestWithContext http.Transport",
	"internal/api/claude_accounts.go":                "Limits http.Client",
	"internal/container/feature_fetch.go":            "Features DialContext Do Do http.Client http.Client http.Client http.DefaultTransport http.NewRequestWithContext http.NewRequestWithContext http.Transport",
	"internal/container/image_pull.go":               "Images DialContext Do cmd.pull cmd.pull http.Client http.NewRequestWithContext http.Transport",
	"internal/egress/gateway.go":                     "Gateway LookupNetIP http.Transport http.Transport httputil.ReverseProxy net.DefaultResolver",
	"internal/agentbridge/bridge.go":                 "Runtime Dial",
	"internal/agentbridge/client.go":                 "Runtime DialContext",
	"internal/herdr/conn.go":                         "Runtime Dial DialContext",
	"internal/orchestrator/bridge_session.go":        "Runtime Dial",
	"internal/herdr/session.go":                      "Runtime DialContext DialContext cmd.--remote",
	"internal/issuetracker/issuetracker.go":          "Trackers Do http.Client http.Client http.Client http.NewRequestWithContext",
	"internal/limits/limits.go":                      "Limits cmd.app-server http.Client http.Client http.Client",
	"internal/limits/opencode.go":                    "Limits Do http.NewRequestWithContext",
	"internal/mcp/http.go":                           "Connections Do http.Client http.Client http.Client http.Client http.NewRequestWithContext",
	"internal/oidc/oidc.go":                          "OIDC Do http.Client http.Client http.Client http.NewRequestWithContext http.NewRequestWithContext",
	"internal/orchestrator/agent_providers.go":       "Models Do http.Client http.NewRequestWithContext",
	"internal/orchestrator/claude_login_identity.go": "Sign-ins Do http.Client http.NewRequestWithContext",
	"internal/orchestrator/issue_tracker.go":         "Trackers cmd.gh cmd.glab http.Client",
	"internal/orchestrator/forge.go":                 "Requests Do http.Client http.Client http.NewRequestWithContext",
	"internal/orchestrator/network.go":               "Transport RoundTrip http.DefaultTransport",
	"internal/orchestrator/notify_email.go":          "Email DialContext smtp.NewClient",
	"internal/orchestrator/thread_codex.go":          "Replies cmd.app-server",
	"internal/orchestrator/updates.go":               "Updates http.Client http.Client",
	"internal/orchestrator/voice.go":                 "Voice http.Client http.Client",
	"internal/orchestrator/voice_settings.go":        "Voice http.Client",
	"internal/speech/speech.go":                      "Voice Do http.Client http.Client http.Client http.NewRequestWithContext",
	"cmd/delta-agent/update.go":                      "Updates Do http.Client http.Client http.NewRequestWithContext",
	"internal/updates/updates.go":                    "Updates Do http.Client http.Client http.Client http.NewRequestWithContext",
	"internal/orchestrator/push.go":                  "Push Do http.Client http.NewRequestWithContext",
	"internal/orchestrator/sign_in_flows.go":         "OIDC http.Client",
	"internal/orchestrator/webhooks.go":              "Webhooks Do http.Client http.NewRequestWithContext",
	"internal/pricing/catalog.go":                    "Pricing Do http.Client http.Client http.Client http.NewRequestWithContext",
	"internal/runner/container.go":                   "Runners http.DefaultTransport http.Transport httputil.ReverseProxy",
	"internal/runner/agentbridge.go":                 "Runtime DialContext",
	"internal/runner/runner.go":                      "Runners Dial DialContext DialContext",
	"internal/runnerapi/events.go":                   "Runners Do http.NewRequestWithContext",
	"internal/runnerapi/move.go":                     "Runners Do Do http.NewRequestWithContext http.NewRequestWithContext",
	"internal/runnerapi/runnerapi.go":                "Runners Do http.Client http.NewRequestWithContext",
	"internal/servetls/servetls.go":                  "ACME acme.Client autocert.Manager",
	"internal/sandbox/launch_linux.go":               "Gateway Dial DialTimeout",
	"internal/termhost/attachclient.go":              "Runtime DialContext DialContext",
	"internal/tunnel/tunnel.go":                      "Runners DialContext Do http.Client http.Client http.Client http.NewRequest http.NewRequestWithContext http.Transport http.Transport",
	"web/src/hooks/useEventStream.ts":                "Panel EventSource",
	"web/src/lib/api.ts":                             "Panel fetch fetch fetch fetch fetch",
	"web/src/lib/push.ts":                            "Push pushManager.subscribe",
	"web/public/sw.js":                               "Push fetch fetch fetch pushManager.subscribe",
}

// networkUses resolves import aliases, including dot imports. Check methods on
// dialers too, even when the dialer is a field or an injected dependency.
func networkUses(file *ast.File) []string {
	packages := map[string]bool{"net/http/httputil": true, "golang.org/x/crypto/acme": true, "net/http": true, "net": true, "net/smtp": true, "net/rpc": true, "crypto/tls": true, "golang.org/x/crypto/acme/autocert": true, "golang.org/x/net/http2": true}
	symbols := map[string]bool{}
	for _, sym := range strings.Fields("http.Client http.Transport http.DefaultClient http.DefaultTransport http.Get http.Head http.Post http.PostForm http.NewRequest http.NewRequestWithContext http2.Transport httputil.ReverseProxy httputil.NewSingleHostReverseProxy acme.Client smtp.SendMail smtp.NewClient autocert.Manager autocert.NewListener net.DefaultResolver") {
		symbols[sym] = true
	}
	imports := map[string]string{}
	for _, imp := range file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if !packages[p] {
			continue
		}
		base := filepath.Base(p)
		alias := base
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		imports[alias] = base
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := v.X.(*ast.Ident); ok {
				sym := imports[x.Name] + "." + v.Sel.Name
				if symbols[sym] {
					out = append(out, sym)
				}
			}
		case *ast.CallExpr:
			// Also cover the literal command arguments used by our Git,
			// skill, forge, image and remote-session clients.
			switch callee := v.Fun.(type) {
			case *ast.SelectorExpr:
				switch callee.Sel.Name {
				case "Command", "CommandContext", "run":
					out = append(out, commandUses(v.Args)...)
				}
			case *ast.Ident:
				switch callee.Name {
				case "append", "gitEnv", "git", "lookup":
					out = append(out, commandUses(v.Args)...)
				}
			}
			if x, ok := v.Fun.(*ast.SelectorExpr); ok {
				name := x.Sel.Name
				if name == "Do" && len(v.Args) == 1 {
					if _, once := v.Args[0].(*ast.FuncLit); !once {
						out = append(out, name)
					}
				}
				if strings.HasPrefix(name, "Dial") || strings.HasPrefix(name, "LookupNet") || strings.HasPrefix(name, "LookupIP") || name == "LookupHost" || name == "RoundTrip" {
					out = append(out, name)
				}
			}
		}
		return true
	})
	for _, imp := range file.Imports {
		if imp.Name != nil && imp.Name.Name == "." {
			p, _ := strconv.Unquote(imp.Path.Value)
			if packages[p] {
				out = append(out, "dot-import")
			}
		}
	}
	slices.Sort(out)
	return out
}

func commandUses(args []ast.Expr) []string {
	var uses []string
	for _, arg := range args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		s, _ := strconv.Unquote(lit.Value)
		switch s {
		case "curl", "wget", "ssh", "scp", "gh", "glab", "az", "fetch", "push", "pull", "clone", "ls-remote", "--remote", "app-server":
			uses = append(uses, "cmd."+s)
		}
	}
	return uses
}

func TestOutboundInventory(t *testing.T) {
	root := "../.."
	doc, err := os.ReadFile(filepath.Join(root, "docs/privacy.md"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	browser := regexp.MustCompile(`\b(fetch|EventSource|WebSocket|XMLHttpRequest|sendBeacon|pushManager\.subscribe)\s*\(`)
	for _, dir := range []string{"cmd", "internal", "web/src", "web/public"} {
		err := fs.WalkDir(os.DirFS(root), dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == "internal/api/dist" || d.Name() == "testdata" || path == "internal/oidc/oidctest" {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, "_test.go") || strings.Contains(path, ".test.") {
				return nil
			}
			var uses []string
			switch filepath.Ext(path) {
			case ".go":
				f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, path), nil, parser.SkipObjectResolution)
				if err != nil {
					return err
				}
				uses = networkUses(f)
			case ".tsx", ".ts", ".js":
				data, err := os.ReadFile(filepath.Join(root, path))
				if err != nil {
					return err
				}
				// Do not mistake prose in a comment for a fetch call.
				for _, line := range strings.Split(string(data), "\n") {
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "*") {
						continue
					}
					for _, m := range browser.FindAllStringSubmatch(line, -1) {
						uses = append(uses, m[1])
					}
				}
				slices.Sort(uses)
			}
			if len(uses) == 0 {
				return nil
			}
			seen[path] = true
			feature, registered, _ := strings.Cut(networkSites[path], " ")
			if registered != strings.Join(uses, " ") || feature == "" || !strings.Contains(string(doc), "**"+feature+"**") {
				t.Errorf("register client and document destination, trigger and payload in docs/privacy.md: %q: %q,", path, "FEATURE "+strings.Join(uses, " "))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for path := range networkSites {
		if !seen[path] {
			t.Errorf("stale registration for %s", path)
		}
	}
}

// Delta Agent reads Claude's plan usage only through Claude Code
// (docs/notes/claude-sign-in-policy.md): nothing it ships names Anthropic's
// usage, profile or reset addresses, or presents itself as Claude Code.
func TestNoDirectClaudeUsageRequests(t *testing.T) {
	banned := []string{"oauth/usage", "oauth/profile", "reset_rate_limits", "rate_limits/reset", "cedar_ember", "claude-cli/", "(external, cli)"}
	scanned := 0
	for _, dir := range []string{"cmd", "internal", "scripts", "web/src", "web/public"} {
		err := fs.WalkDir(os.DirFS("../.."), dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == "internal/api/dist" || d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, "_test.go") || strings.Contains(path, ".test.") || !d.Type().IsRegular() {
				return nil
			}
			data, err := os.ReadFile(filepath.Join("../..", path))
			if err != nil {
				return err
			}
			scanned++
			for _, b := range banned {
				if strings.Contains(string(data), b) {
					t.Errorf("%s names %q: plan usage comes from Claude Code only", path, b)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned < 500 {
		t.Fatalf("looked at %d files only", scanned)
	}
}

func TestInventoryDetectsNewClient(t *testing.T) {
	for _, s := range []string{"var client h.Client", "var client = new(h.Client)", "var send = h.Get", "var client = h.DefaultClient", "func f(){d.DialContext(ctx,network,addr)}"} {
		f, err := parser.ParseFile(token.NewFileSet(), "sample.go", fmt.Sprintf("package sample\nimport h %q\n%s", "net/http", s), 0)
		if err != nil || len(networkUses(f)) == 0 {
			t.Errorf("missed %s (%v)", s, err)
		}
	}
}
