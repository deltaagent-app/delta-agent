package prompt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/agentcheck"
)

// The compatibility matrix. testdata/fixtures.json records the CLI
// version each recorded screen was captured with and the private formats
// Delta Agent reads; internal/agentcheck holds the range Delta Agent says it was
// tested with. TestCompatibilityMatrix keeps the three in step:
//
//   - every screen in testdata has an entry, and every entry a screen that
//     some test reads;
//   - a screen that shows the CLI's banner was recorded with the version it
//     shows;
//   - the newest tested major.minor of each agent is backed by a recorded
//     screen, and no screen is newer;
//   - docs/compatibility.md is what this test renders.
//
// `make compat` (DELTA_AGENT_UPDATE_COMPAT=1) writes the document.

const compatDoc = "../../docs/compatibility.md"

type compatManifest struct {
	Screens []compatScreen `json:"screens"`
	Formats []compatFormat `json:"formats"`
}

type compatScreen struct {
	File    string `json:"file"`
	Agent   string `json:"agent"`
	Version string `json:"version"`
	Shows   string `json:"shows"`
}

type compatFormat struct {
	Agent   string `json:"agent"`
	Version string `json:"version"`
	What    string `json:"what"`
	Where   string `json:"where"`
	Package string `json:"package"`
}

// compatLabels are the agents' product names.
var compatLabels = map[string]string{
	agentcheck.Claude:   "Claude Code",
	agentcheck.Codex:    "Codex",
	agentcheck.OpenCode: "OpenCode",
	agentcheck.Agy:      "Antigravity CLI",
}

// compatReaders are the packages whose tests read the recorded screens, and
// what they check with them.
var compatReaders = []struct{ dir, label string }{
	{".", "dialog parsing"},
	{"../termhost", "agent status (built-in host)"},
	{"../orchestrator", "answers and rules"},
	{"../vt", "terminal emulator"},
	{"../transcript", "log reading"},
}

// compatBanners find the version a screen's banner shows.
var compatBanners = map[string]*regexp.Regexp{
	agentcheck.Claude: regexp.MustCompile(`Claude Code v(\d+\.\d+\.\d+)`),
	agentcheck.Codex:  regexp.MustCompile(`OpenAI Codex \(v(\d+\.\d+\.\d+)\)`),
}

func TestCompatibilityMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m compatManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("testdata/fixtures.json: %v", err)
	}

	files, err := filepath.Glob(filepath.Join("testdata", "*.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, s := range m.Screens {
		if listed[s.File] {
			t.Errorf("%s is listed twice", s.File)
		}
		listed[s.File] = true
	}
	for _, f := range files {
		if !listed[filepath.Base(f)] {
			t.Errorf("testdata/%s has no entry in testdata/fixtures.json: add the CLI version it was captured with", filepath.Base(f))
		}
	}

	readers := compatReadersOf(t)
	newest := map[string][3]int{}
	for _, s := range m.Screens {
		if _, ok := compatLabels[s.Agent]; !ok {
			t.Errorf("%s: unknown agent %q", s.File, s.Agent)
			continue
		}
		if s.Shows == "" {
			t.Errorf("%s: say what the screen shows", s.File)
		}
		v, ok := compatVersion(s.Version)
		if !ok {
			t.Errorf("%s: version %q is not major.minor or major.minor.patch", s.File, s.Version)
			continue
		}
		data, err := os.ReadFile(filepath.Join("testdata", s.File))
		if err != nil {
			t.Errorf("%s: %v", s.File, err)
			continue
		}
		if re := compatBanners[s.Agent]; re != nil {
			if got := re.FindStringSubmatch(Plain(string(data))); got != nil && got[1] != s.Version {
				t.Errorf("%s: the screen shows version %s, the manifest says %s", s.File, got[1], s.Version)
			}
		}
		if len(readers[strings.TrimSuffix(s.File, ".ansi")]) == 0 {
			t.Errorf("%s: no test reads this screen", s.File)
		}
		if c := agentcheck.Compatibility(s.Agent, s.Version); c == agentcheck.CompatNew {
			r, _ := agentcheck.RangeFor(s.Agent)
			t.Errorf("%s was recorded with %s %s, newer than the newest tested %s: raise Verified in internal/agentcheck",
				s.File, s.Agent, s.Version, r.Verified)
		}
		if cur, ok := newest[s.Agent]; !ok || compareVersions(v, cur) > 0 {
			newest[s.Agent] = v
		}
	}
	for _, kind := range agentcheck.Kinds() {
		r, _ := agentcheck.RangeFor(kind)
		verified, _ := compatVersion(r.Verified)
		got, ok := newest[kind]
		if !ok || got[0] != verified[0] || got[1] != verified[1] {
			t.Errorf("%s: internal/agentcheck says it was tested up to %s, but no recorded screen is from %s.x: record one, or lower Verified",
				kind, r.Verified, r.Verified)
		}
	}
	for _, f := range m.Formats {
		if _, ok := compatLabels[f.Agent]; !ok || f.What == "" || f.Where == "" || f.Package == "" {
			t.Errorf("format entry %+v is incomplete", f)
		}
		if _, ok := compatVersion(f.Version); !ok {
			t.Errorf("format entry %q: version %q", f.What, f.Version)
		}
	}
	if t.Failed() {
		return
	}

	doc := renderCompat(m, readers)
	if os.Getenv("DELTA_AGENT_UPDATE_COMPAT") == "1" {
		if err := os.WriteFile(compatDoc, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(compatDoc)
	if err != nil || string(have) != doc {
		t.Fatalf("docs/compatibility.md is out of date: run make compat")
	}
}

// compatReadersOf maps each fixture name to the labels of the packages whose
// tests name it ("claude_bash" or "claude_bash.ansi").
func compatReadersOf(t *testing.T) map[string][]string {
	t.Helper()
	names := regexp.MustCompile(`"((?:claude|codex|opencode|agy)[a-z0-9_]*)(?:\.ansi)?"`)
	out := map[string][]string{}
	for _, r := range compatReaders {
		tests, err := filepath.Glob(filepath.Join(r.dir, "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, path := range tests {
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range names.FindAllStringSubmatch(string(src), -1) {
				seen[m[1]] = true
			}
		}
		for name := range seen {
			out[name] = append(out[name], r.label)
		}
	}
	return out
}

// compatVersion reads "2.1" or "2.1.346"; a missing patch reads as 0.
func compatVersion(s string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareVersions(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// renderCompat writes docs/compatibility.md.
func renderCompat(m compatManifest, readers map[string][]string) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	cell := func(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

	w("# Agent CLI compatibility\n\n")
	w("<!-- Generated by `make compat` from internal/agentcheck's ranges and\n")
	w("internal/prompt/testdata/fixtures.json. Edit those, not this file. -->\n\n")
	w("Delta Agent drives Claude Code, Codex, OpenCode and Antigravity CLI through their terminal and\n")
	w("reads their own files. Neither is a public interface: Delta Agent recognises\n")
	w("dialogs and the agent's status by the exact text each CLI draws, and finds\n")
	w("the conversation in each CLI's private log layout. A CLI release can change\n")
	w("either, so this page lists the versions Delta Agent was tested with and the\n")
	w("evidence for each: the recorded screens its tests run on, and the files and\n")
	w("endpoints it reads.\n\n")

	w("## Tested versions\n\n")
	w("| Agent | Oldest supported | Newest tested | Recorded screens |\n")
	w("| --- | --- | --- | --- |\n")
	for _, kind := range agentcheck.Kinds() {
		r, _ := agentcheck.RangeFor(kind)
		var versions []string
		for _, s := range m.Screens {
			if s.Agent == kind {
				versions = append(versions, s.Version)
			}
		}
		slices.SortFunc(versions, func(a, b string) int {
			va, _ := compatVersion(a)
			vb, _ := compatVersion(b)
			return compareVersions(va, vb)
		})
		span := ""
		if len(versions) > 0 {
			span = fmt.Sprintf("%d, recorded with %s to %s", len(versions), versions[0], versions[len(versions)-1])
		}
		w("| %s | %s | %s.x | %s |\n", compatLabels[kind], r.Min, r.Verified, span)
	}
	w("\n")
	w("What Delta Agent does with the version it finds:\n\n")
	w("- Every run records the version of the CLI it started, shown in the task's\n")
	w("  Run panel and in a screen capture.\n")
	w("- A version **older** than supported may lack a flag or a log format Delta Agent\n")
	w("  relies on: `delta-agent doctor`, Settings › Health and Settings › Agent\n")
	w("  platforms warn, and the task's conversation says so with the update command.\n")
	w("- A version **newer** than tested usually works. The same places warn, and the\n")
	w("  conversation says it once per task, so a task that misbehaves (approvals not\n")
	w("  shown, no conversation) points at the likely cause.\n")
	w("- A dialog Delta Agent cannot read is shown as such in the task: its screen text,\n")
	w("  raw keys to answer it, and **Capture screen** to download the screen with its\n")
	w("  styling and the CLI's version for a bug report. Such a capture becomes a new\n")
	w("  recorded screen below.\n\n")

	w("## Recorded screens\n\n")
	w("Screens captured from a real CLI (`internal/prompt/testdata/*.ansi`), with\n")
	w("the version each was captured with: a minor version alone where the patch\n")
	w("was not recorded. Each is read by the tests of the packages named.\n")
	for _, kind := range agentcheck.Kinds() {
		w("\n### %s\n\n", compatLabels[kind])
		w("| Screen | Shows | Recorded with | Checked by |\n")
		w("| --- | --- | --- | --- |\n")
		for _, s := range m.Screens {
			if s.Agent != kind {
				continue
			}
			name := strings.TrimSuffix(s.File, ".ansi")
			w("| `%s` | %s | %s | %s |\n", name, cell(s.Shows), s.Version, strings.Join(readers[name], ", "))
		}
	}

	w("\n## Files and endpoints Delta Agent reads\n\n")
	w("Private formats outside the terminal, with the version each was last\n")
	w("verified against.\n\n")
	w("| Agent | What | Where | Verified with | Read by |\n")
	w("| --- | --- | --- | --- | --- |\n")
	for _, kind := range agentcheck.Kinds() {
		for _, f := range m.Formats {
			if f.Agent == kind {
				w("| %s | %s | %s | %s | `%s` |\n", compatLabels[kind], cell(f.What), cell(f.Where), f.Version, f.Package)
			}
		}
	}

	w("\n## Keeping this current\n\n")
	w("- A new screen goes in `internal/prompt/testdata` with an entry in\n")
	w("  `fixtures.json`, and a test that reads it. When it is from a newer\n")
	w("  major.minor, raise `Verified` in `internal/agentcheck`; `make compat`\n")
	w("  rewrites this page and `go test ./internal/prompt` fails until it is\n")
	w("  (docs/development.md, \"Support a new agent CLI release\").\n")
	w("- The scheduled pipeline job `agent-compat` (`scripts/agent-compat.sh`)\n")
	w("  installs the latest release of each CLI, runs the fixture and parser tests,\n")
	w("  asks each CLI for its version and sign-in, and, where an agent's\n")
	w("  credentials are configured, runs `scripts/smoke.sh` against it. It files an\n")
	w("  issue when a release is newer than tested or a check fails\n")
	w("  (docs/development.md, \"Agent CLI compatibility job\").\n")
	return b.String()
}
