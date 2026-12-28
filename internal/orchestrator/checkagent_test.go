//go:build linux

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeSudo is a sudo stand-in for checks run as the agent user. It logs
// each call's arguments to <dir>/calls, refuses every call while
// <dir>/refuse exists and kill calls while <dir>/refuse-kill exists (with
// sudo's message), sets HOME for -H, and runs the command after "--" as the
// same user. It does not reset the environment, so the command sees exactly
// what the server gave sudo.
type fakeSudo struct {
	dir, bin, home string
}

func newFakeSudo(t *testing.T) *fakeSudo {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "agent-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "sudo")
	q := func(name string) string { return shellQuote(filepath.Join(dir, name)) }
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >>" + q("calls") + "\n" +
		"if [ -e " + q("refuse") + " ]; then echo 'sudo: a password is required' >&2; exit 1; fi\n" +
		"case \"$*\" in *platform-check-kill*)\n" +
		"  if [ -e " + q("refuse-kill") + " ]; then echo 'sudo: a password is required' >&2; exit 1; fi;;\n" +
		"esac\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  case \"$1\" in\n" +
		"    --) shift; break;;\n" +
		"    -u) shift 2;;\n" +
		"    -H) HOME=" + shellQuote(home) + "; export HOME; shift;;\n" +
		"    *) shift;;\n" +
		"  esac\n" +
		"done\n" +
		"exec \"$@\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &fakeSudo{dir: dir, bin: bin, home: home}
}

func (s *fakeSudo) calls(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(s.dir, "calls"))
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func (s *fakeSudo) refuse(t *testing.T, what string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, what), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// agentCheckSetup is an orchestrator with [agent_user] set (ACL tools faked,
// sudo the fake above) and a stopped task with one run in a project.
func agentCheckSetup(t *testing.T, exists bool) (*Orchestrator, *agentUserStub, *fakeSudo, string, string) {
	t.Helper()
	stub := stubAgentUser(t, exists)
	sudo := newFakeSudo(t)
	agentLookPath = func(name string) (string, error) {
		if name == "sudo" {
			return sudo.bin, nil
		}
		return "/usr/bin/" + name, nil
	}
	o, st, _ := newPhase3Test(t, agentUserConfig(t.TempDir()))
	project := createCheckProject(t, st)
	repo := createCheckTask(t, st, project, "tsk_ac", model.TaskStopped, nil)
	return o, stub, sudo, project, repo
}

func runAgentChecks(t *testing.T, o *Orchestrator) {
	t.Helper()
	if _, err := o.RunChecks(context.Background(), "tsk_ac", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
}

// With [agent_user] set a check runs as the agent user: the directory is
// granted to the account, a probe proves sudo starts the account's login
// shell there, then the command runs through the same sudo line with only
// the terminal and locale variables (never DELTA_AGENT_TOKEN or the server's
// other variables) and the account's own HOME.
func TestChecksRunAsAgentUser(t *testing.T) {
	t.Setenv(envPlatformToken, "s3cret-token")
	t.Setenv("OPERATOR_API_KEY", "operator-secret")
	t.Setenv("LANG", "C.UTF-8")
	o, stub, sudo, project, repo := agentCheckSetup(t, true)
	envFile := filepath.Join(t.TempDir(), "check.env")
	command := "env > " + shellQuote(envFile) + "; pwd; " +
		"echo \"session $(cut -d' ' -f6 /proc/$$/stat) pid $$\"; echo boom; exit 3"
	createCheck(t, o, project, "verify", command, testCheckTimeoutSeconds, true)

	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckFailed, 1))
	if runs[0].ExitCode == nil || *runs[0].ExitCode != 3 || !strings.Contains(runs[0].Output, "boom") {
		t.Fatalf("result = %+v, want exit 3 with the command's output", runs[0])
	}
	if !strings.Contains(runs[0].Output, repo) {
		t.Errorf("the command did not run in %s: %q", repo, runs[0].Output)
	}
	// The fake sudo execs the command, so the check's shell is the process
	// started: it leads a session of its own, away from the server's
	// terminal.
	var sid, pid string
	for _, line := range strings.Split(runs[0].Output, "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "session" {
			sid, pid = f[1], f[3]
		}
	}
	if sid == "" || sid != pid {
		t.Errorf("the check does not lead its own session (session %q, pid %q): %q", sid, pid, runs[0].Output)
	}

	prefix := "-n -u platform-agent -H --preserve-env=" + strings.Join(agentKeepEnv, ",") +
		" -- /bin/sh -lc " + agentCheckScript + " platform-check " + repo + " "
	calls := sudo.calls(t)
	if len(calls) < 2 || calls[0] != prefix+":" || calls[1] != prefix+command {
		t.Fatalf("sudo calls = %q\nwant the probe, then the check:\n%s:\n%s%s", calls, prefix, prefix, command)
	}

	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("the command did not run: %v", err)
	}
	env := string(raw)
	for _, banned := range []string{envPlatformToken + "=", "s3cret", "OPERATOR_API_KEY", "operator-secret"} {
		if strings.Contains(env, banned) {
			t.Errorf("the check's environment holds %q:\n%s", banned, env)
		}
	}
	for _, want := range []string{"LANG=C.UTF-8\n", "HOME=" + sudo.home + "\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("the check's environment lacks %q:\n%s", want, env)
		}
	}

	grant := "setfacl -R -m " + agentTreeSpec(&agentIdentity{Name: "platform-agent"}) + " " + repo
	if !containsString(stub.log(), grant) {
		t.Errorf("the check's directory was not granted to the agent user; calls:\n%s", strings.Join(stub.log(), "\n"))
	}
}

// A check that sudo will not start as the agent user fails with sudo's
// message and never runs as the server's user.
func TestAgentCheckNeverFallsBackToServerUser(t *testing.T) {
	o, _, sudo, project, repo := agentCheckSetup(t, true)
	sudo.refuse(t, "refuse")
	marker := filepath.Join(repo, "ran")
	createCheck(t, o, project, "verify", "touch "+shellQuote(marker), testCheckTimeoutSeconds, true)

	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckError, 1))
	for _, want := range []string{
		"cannot start as the agent user", "sudo -n -u platform-agent", "a password is required",
		"checks never run as the server's user",
	} {
		if !strings.Contains(runs[0].Reason, want) {
			t.Errorf("reason %q lacks %q", runs[0].Reason, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the check ran")
	}
	if calls := sudo.calls(t); len(calls) != 1 || !strings.HasSuffix(calls[0], " :") {
		t.Errorf("sudo calls = %q, want only the probe", calls)
	}
}

// A configured agent user that does not exist fails the check before sudo
// is asked.
func TestAgentCheckFailsWithoutAccount(t *testing.T) {
	o, _, sudo, project, repo := agentCheckSetup(t, false)
	marker := filepath.Join(repo, "ran")
	createCheck(t, o, project, "verify", "touch "+shellQuote(marker), testCheckTimeoutSeconds, true)

	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckError, 1))
	for _, want := range []string{`agent user "platform-agent"`, "checks never run as the server's user"} {
		if !strings.Contains(runs[0].Reason, want) {
			t.Errorf("reason %q lacks %q", runs[0].Reason, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the check ran")
	}
	if calls := sudo.calls(t); len(calls) != 0 {
		t.Errorf("sudo was called: %q", calls)
	}
}

// A timeout kills the check's whole tree through kill run as the agent
// user, never by the server signalling it: its process group, and a child
// that left the group with setsid and ignores SIGTERM, which the first pass
// finds below sudo and the SIGKILL pass finds again after its parent died.
func TestAgentCheckTimeoutKillsTreeAsAgentUser(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not installed")
	}
	o, _, sudo, project, _ := agentCheckSetup(t, true)
	dir := t.TempDir()
	inGroup := filepath.Join(dir, "group.pid")
	escaped := filepath.Join(dir, "escaped.pid")
	createCheck(t, o, project, "slow",
		"sleep 60 & echo $! > "+shellQuote(inGroup)+"; "+
			"setsid sh -c 'trap \"\" TERM; exec sleep 60' >/dev/null 2>&1 & echo $! > "+shellQuote(escaped)+"; wait",
		1, true)

	start := time.Now()
	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckTimeout, 1))
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	if !strings.Contains(runs[0].Reason, "timed out") || strings.Contains(runs[0].Reason, "could not be stopped") {
		t.Errorf("reason = %q", runs[0].Reason)
	}
	assertProcessGone(t, inGroup)
	assertProcessGone(t, escaped)

	raw, _ := os.ReadFile(escaped)
	escapedPID := strings.TrimSpace(string(raw))
	kills := map[string]string{}
	for _, c := range sudo.calls(t) {
		if i := strings.Index(c, "platform-check-kill "); i >= 0 {
			if !strings.HasPrefix(c, "-n -u platform-agent -- /bin/sh -c "+checkrun.AgentKillScript+" ") {
				t.Errorf("kill not run as the agent user: %q", c)
			}
			sig, targets, _ := strings.Cut(c[i+len("platform-check-kill "):], " ")
			kills[sig] = targets
		}
	}
	for _, sig := range []string{"TERM", "KILL"} {
		if !strings.Contains(" "+kills[sig]+" ", " -"+escapedPID+" ") {
			t.Errorf("%s pass targets %q, want the escaped child's group -%s", sig, kills[sig], escapedPID)
		}
	}
}

// After a normal exit what is left of the check's process group is killed
// as the agent user.
func TestAgentCheckKillsLeftoversAfterExit(t *testing.T) {
	o, _, sudo, project, _ := agentCheckSetup(t, true)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	createCheck(t, o, project, "stray",
		"sleep 60 >/dev/null 2>&1 & echo $! > "+shellQuote(pidFile)+"; exit 0", testCheckTimeoutSeconds, true)

	runAgentChecks(t, o)
	waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckPassed, 1))
	assertProcessGone(t, pidFile)
	killed := false
	for _, c := range sudo.calls(t) {
		killed = killed || strings.Contains(c, "platform-check-kill KILL -")
	}
	if !killed {
		t.Errorf("no kill as the agent user after the exit: %q", sudo.calls(t))
	}
}

// A check whose processes cannot be killed as the agent user is given up
// on after a bounded wait, and its result says it may still be running.
func TestAgentCheckThatCannotBeStoppedIsReported(t *testing.T) {
	prev := checkKillWait
	checkKillWait = time.Second
	t.Cleanup(func() { checkKillWait = prev })
	o, _, sudo, project, _ := agentCheckSetup(t, true)
	sudo.refuse(t, "refuse-kill")
	pidFile := filepath.Join(t.TempDir(), "check.pid")
	createCheck(t, o, project, "stuck", "echo $$ > "+shellQuote(pidFile)+"; sleep 30", 1, true)

	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckTimeout, 1))
	if raw, err := os.ReadFile(pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	for _, want := range []string{"timed out after 1s", "could not be stopped", "a password is required"} {
		if !strings.Contains(runs[0].Reason, want) {
			t.Errorf("reason %q lacks %q", runs[0].Reason, want)
		}
	}
}
