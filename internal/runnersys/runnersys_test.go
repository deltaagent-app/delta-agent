//go:build unix

package runnersys

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// machine is a Machine on temporary folders and its handler.
func machine(t *testing.T) (*Machine, http.Handler) {
	t.Helper()
	m := &Machine{DataDir: t.TempDir(), Home: t.TempDir()}
	mux := http.NewServeMux()
	m.Routes(mux)
	return m, mux
}

// do posts req to path and decodes the answer into resp; it returns the
// status and, for an error, its code.
func do(t *testing.T, h http.Handler, path string, req, resp any) (int, string) {
	t.Helper()
	method, body := http.MethodGet, []byte(nil)
	if req != nil {
		method = http.MethodPost
		var err error
		if body, err = json.Marshal(req); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(body)))
	if rec.Code/100 != 2 {
		var payload struct {
			Error runnerapi.Error `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		return rec.Code, payload.Error.Code
	}
	if resp != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), resp); err != nil {
			t.Fatalf("%s: decode %q: %v", path, rec.Body.String(), err)
		}
	}
	return rec.Code, ""
}

func TestFacts(t *testing.T) {
	m, h := machine(t)
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/4242")
	var f runnerapi.Facts
	if status, _ := do(t, h, runnerapi.PathSysFacts, nil, &f); status != http.StatusOK {
		t.Fatalf("facts: status %d", status)
	}
	if f.DataDir != m.DataDir || f.Home != m.Home || f.UID != os.Getuid() || f.Env["XDG_RUNTIME_DIR"] != "/run/user/4242" {
		t.Fatalf("facts = %+v", f)
	}
	if _, leaked := f.Env["SECRET_TOKEN"]; leaked {
		t.Fatal("facts carry a variable they do not name")
	}
}

func TestExec(t *testing.T) {
	_, h := machine(t)
	dir := t.TempDir()
	var out runnerapi.ExecResponse
	do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{
		Argv: []string{"/bin/sh", "-c", `cat; pwd; echo "$ONLY"; echo err >&2`}, Dir: dir,
		Env: []string{"ONLY=this"}, Stdin: []byte("in\n"),
	}, &out)
	if out.ExitCode != 0 || out.Err() != nil || string(out.Stdout) != "in\n"+dir+"\nthis\n" || string(out.Stderr) != "err\n" {
		t.Fatalf("exec = %+v (%q, %q)", out, out.Stdout, out.Stderr)
	}
	// No shell is put in front of argv: its words reach the program as
	// they are.
	do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{Argv: []string{"/bin/echo", "$HOME", "a b"}}, &out)
	if string(out.Stdout) != "$HOME a b\n" {
		t.Fatalf("argv went through a shell: %q", out.Stdout)
	}
	do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{Argv: []string{"/bin/sh", "-c", "exit 3"}}, &out)
	if out.ExitCode != 3 || out.Err() == nil {
		t.Fatalf("a failing command = %+v", out)
	}
	do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{Argv: []string{"/bin/sleep", "5"}, TimeoutMS: 100}, &out)
	if out.ExitCode != -1 || out.Err() == nil {
		t.Fatalf("a command past its bound = %+v", out)
	}
	do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{Argv: []string{"/bin/sh", "-c", "head -c 100 /dev/zero"}, MaxOutput: 10}, &out)
	if len(out.Stdout) != 10 {
		t.Fatalf("output past its bound: %d bytes", len(out.Stdout))
	}
	if status, code := do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{}, nil); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("no argv: %d %q", status, code)
	}
	if status, _ := do(t, h, runnerapi.PathSysExec, runnerapi.ExecRequest{Argv: []string{"true"}, Dir: "rel"}, nil); status != http.StatusBadRequest {
		t.Fatalf("a relative folder: %d", status)
	}
}

func TestFiles(t *testing.T) {
	m, h := machine(t)
	path := filepath.Join(m.DataDir, "task-scope", "tsk_1", "bin", "claude")
	if status, _ := do(t, h, runnerapi.PathSysWrite, runnerapi.WriteRequest{
		Path: path, Data: []byte("#!/bin/sh\n"), Mode: 0o700, DirMode: 0o700,
	}, nil); status != http.StatusOK {
		t.Fatalf("write: %d", status)
	}
	var st runnerapi.StatResponse
	do(t, h, runnerapi.PathSysStat, runnerapi.StatRequest{Path: path}, &st)
	if !st.Exists || st.FileMode().Perm() != 0o700 || !st.FileMode().IsRegular() || !st.Owned || st.UID != os.Getuid() || st.Size != 10 {
		t.Fatalf("stat = %+v", st)
	}
	var read runnerapi.FileReadResponse
	do(t, h, runnerapi.PathSysRead, runnerapi.ReadRequest{Path: path}, &read)
	if string(read.Data) != "#!/bin/sh\n" {
		t.Fatalf("read = %q", read.Data)
	}
	if status, code := do(t, h, runnerapi.PathSysRead, runnerapi.ReadRequest{Path: path, Max: 4}, nil); status/100 == 2 || code != runnerapi.CodeTooLarge {
		t.Fatalf("a read past its bound: %d %q", status, code)
	}
	// A file that is not there is a stat without Exists, and a read that
	// is not found.
	do(t, h, runnerapi.PathSysStat, runnerapi.StatRequest{Path: path + ".gone"}, &st)
	if st.Exists {
		t.Fatalf("stat of a missing file = %+v", st)
	}
	if status, code := do(t, h, runnerapi.PathSysRead, runnerapi.ReadRequest{Path: path + ".gone"}, nil); status != http.StatusNotFound || code != runnerapi.CodeNotFound {
		t.Fatalf("read of a missing file: %d %q", status, code)
	}

	link := filepath.Join(m.DataDir, "link")
	for _, target := range []string{"/bin/true", "/bin/false"} {
		if status, _ := do(t, h, runnerapi.PathSysSymlink, runnerapi.SymlinkRequest{Target: target, Link: link}, nil); status != http.StatusOK {
			t.Fatalf("symlink to %s: %d", target, status)
		}
	}
	if got, err := os.Readlink(link); err != nil || got != "/bin/false" {
		t.Fatalf("link = %q, %v; want it replaced", got, err)
	}

	var list runnerapi.ListResponse
	do(t, h, runnerapi.PathSysList, runnerapi.ListRequest{Path: filepath.Dir(path)}, &list)
	if len(list.Entries) != 1 || list.Entries[0].Name != "claude" || !list.Entries[0].Regular || list.Entries[0].ModTime.IsZero() {
		t.Fatalf("list = %+v", list.Entries)
	}

	dir := filepath.Join(m.DataDir, "task-scope")
	if status, _ := do(t, h, runnerapi.PathSysRemove, runnerapi.RemoveRequest{Path: dir}, nil); status == http.StatusOK {
		t.Fatal("a folder that is not empty was removed without all")
	}
	if status, _ := do(t, h, runnerapi.PathSysRemove, runnerapi.RemoveRequest{Path: dir, All: true}, nil); status != http.StatusOK {
		t.Fatalf("remove all: %d", status)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("removed folder: %v", err)
	}
	// The machine's own roots are never removed.
	for _, root := range []string{"/", m.Home, m.DataDir} {
		if status, _ := do(t, h, runnerapi.PathSysRemove, runnerapi.RemoveRequest{Path: root, All: true}, nil); status == http.StatusOK {
			t.Fatalf("removing %s succeeded", root)
		}
	}
	if _, err := os.Stat(m.DataDir); err != nil {
		t.Fatalf("data dir: %v", err)
	}
}

func TestLookPath(t *testing.T) {
	_, h := machine(t)
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "agent"), []byte("#!/bin/sh\n# "+dir+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var out runnerapi.LookPathResponse
	do(t, h, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: "agent", Dirs: []string{first, second}}, &out)
	if out.Path != filepath.Join(first, "agent") || out.Dir != first || !strings.HasPrefix(string(out.Head), "#!/bin/sh\n") {
		t.Fatalf("look = %+v", out)
	}
	do(t, h, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: "agent", Dirs: []string{second}}, &out)
	if out.Dir != second {
		t.Fatalf("look in the second folder = %+v", out)
	}
	if status, code := do(t, h, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: "agent", Dirs: []string{t.TempDir()}}, nil); status != http.StatusNotFound || code != runnerapi.CodeNotFound {
		t.Fatalf("a name in no folder: %d %q", status, code)
	}
	if status, _ := do(t, h, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: "../agent"}, nil); status != http.StatusBadRequest {
		t.Fatalf("a path for a name: %d", status)
	}
}

func TestUser(t *testing.T) {
	_, h := machine(t)
	if status, code := do(t, h, runnerapi.PathSysUser, runnerapi.UserRequest{Name: "platform-no-such-user"}, nil); status != http.StatusNotFound || code != runnerapi.CodeNotFound {
		t.Fatalf("an unknown user: %d %q", status, code)
	}
}
