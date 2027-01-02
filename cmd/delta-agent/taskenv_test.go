package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestClearTaskEnv(t *testing.T) {
	keys := []string{"TOKEN", "RUNNER_TOKEN", "TASK_ID", "PROJECT_ID", "URL", "AGENT_ENV", "TASK_SCOPE"}
	for _, key := range keys {
		t.Setenv("DELTA_AGENT_"+key, "inherited")
	}
	started, invoking := startedInTask, invokingTask
	t.Cleanup(func() { startedInTask, invokingTask = started, invoking })
	clearTaskEnv()
	for _, key := range keys {
		if _, ok := os.LookupEnv("DELTA_AGENT_" + key); ok {
			t.Errorf("DELTA_AGENT_%s leaked", key)
		}
	}
	// serve still learns which task started it.
	if !startedInTask || invokingTask.ID != "inherited" || invokingTask.Scope != "inherited" {
		t.Errorf("started in task = %t, invoking task = %+v", startedInTask, invokingTask)
	}
}

// TestMainProcess is not a test: the one below starts it as the binary.
func TestMainProcess(t *testing.T) {
	args := os.Getenv("TEST_MAIN_ARGS")
	if args == "" {
		t.Skip("started by TestAPICommandsCallAsTheirTask")
	}
	os.Args = append([]string{"delta-agent"}, strings.Split(args, "\n")...)
	main()
}

// A command an agent runs in its task calls as that agent, not as the operator.
func TestAPICommandsCallAsTheirTask(t *testing.T) {
	var mu sync.Mutex
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		tokens = append(tokens, r.Header.Get("Authorization"))
		http.Error(w, `{"error":{"code":"not_found","message":"no"}}`, http.StatusNotFound)
	}))
	defer srv.Close()
	dir := t.TempDir()
	for name, tc := range map[string]struct{ args, in string }{
		"task":    {args: "task\nlist"},
		"issue":   {args: "issue\nlist"},
		"project": {args: "project\nlist"},
		"mcp": {args: "mcp", in: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_list","arguments":{}}}
`},
	} {
		mu.Lock()
		tokens = nil
		mu.Unlock()
		cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
		cmd.Stdin = strings.NewReader(tc.in)
		cmd.Env = append(os.Environ(), "TEST_MAIN_ARGS="+tc.args+"\n--config\n"+filepath.Join(dir, "config.toml"),
			"HOME="+dir, "XDG_CONFIG_HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_STATE_HOME="+dir,
			"DELTA_AGENT_URL="+srv.URL, "DELTA_AGENT_TOKEN=plt_run_mine", "DELTA_AGENT_PROJECT_ID=", "DELTA_AGENT_TASK_ID=")
		out, _ := cmd.CombinedOutput()
		mu.Lock()
		if len(tokens) == 0 || tokens[0] != "Bearer plt_run_mine" {
			t.Errorf("%s called with %q\n%s", name, tokens, out)
		}
		mu.Unlock()
	}
}
