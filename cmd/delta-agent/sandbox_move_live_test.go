//go:build linux

package main

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/modelstub"
)

// TestLiveSandboxMove moves a filled project into the sandbox and back in a
// real server, with the installed Claude Code against the stand-in model of
// TestLiveSandboxEscapes: a running task finishes the way it started, a queued
// one, a schedule and a trigger follow the project, an agent can do none of it,
// and going back gives every stored value again.
//
// SANDBOX_LIVE_OLD=<an older delta-agent binary> has that version make and fill
// the database, and then looks at the upgrade as well: nothing differs until the
// move.
//
//	SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxMove ./cmd/delta-agent
func TestLiveSandboxMove(t *testing.T) {
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1 to run the installed agent CLIs against a stand-in model")
	}
	s := newLiveServer(t, "bubblewrap")
	if s.real["claude"] == "" {
		t.Skip("claude is not installed")
	}
	bin := filepath.Join(s.dir, "delta-agent")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Outside the sandbox Claude uses the person's own home.
	liveWrite(t, filepath.Join(s.person, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	where := []modelstub.Step{liveShell(`echo "home $HOME"; echo "token $DELTA_AGENT_TOKEN"`), {Text: "done"}}
	s.rest = &modelstub.Server{Steps: []modelstub.Step{liveShell("sleep 2"), {Text: "done"}}}

	first := bin
	if old := os.Getenv("SANDBOX_LIVE_OLD"); old != "" {
		first = old
	}
	stop := s.serve(t, first)
	s.project = fmt.Sprint(s.must(t, "POST", "/api/projects", map[string]any{"name": "Live", "path": s.repo, "permission_mode": "edit"})["id"])
	in := "?project_id=" + s.project
	s.must(t, "PATCH", "/api/projects/"+s.project, map[string]any{"permission_mode": "edit"})
	add := func(kind, name string, body map[string]any) string {
		t.Helper()
		maps.Copy(body, map[string]any{"name": name, "prompt": "Say done.", "agent_kind": "claude", "repo_path": s.repo, "project_id": s.project})
		out := s.must(t, "POST", "/api/"+kind+in, body)
		if inner, ok := out[strings.TrimSuffix(kind, "s")].(map[string]any); ok {
			out = inner
		}
		return fmt.Sprint(out["id"])
	}
	ids := map[string]string{}
	for _, mode := range []string{"cli", "edit", "sandbox", "full"} {
		ids["template "+mode] = add("templates", "t "+mode, map[string]any{"permission_mode": mode})
		ids["schedule "+mode] = add("schedules", "s "+mode, map[string]any{"permission_mode": mode, "interval_minutes": 1440, "enabled": false})
		ids["trigger "+mode] = add("triggers", "g "+mode, map[string]any{"permission_mode": mode, "enabled": true})
	}
	for kind, pattern := range map[string]string{"command": "go test", "fetch": "docs.example.org", "edit": "docs/"} {
		body := map[string]any{"kind": kind, "pattern": pattern, "project_id": s.project, "enabled": true}
		if kind == "command" {
			body["match"] = "prefix"
		}
		s.must(t, "POST", "/api/dialog-rules"+in, body)
	}

	// stored is what the project, its rows and its rules hold, without what
	// only tells when.
	stored := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		p := s.must(t, "GET", "/api/projects/"+s.project, nil)
		for _, k := range []string{"permission_mode", "unattended_permission_mode", "sandbox", "sandbox_settings", "sandbox_personal", "sandbox_exception"} {
			out["project "+k] = fmt.Sprint(p[k])
		}
		for _, kind := range []string{"templates", "schedules", "triggers", "dialog-rules"} {
			list := s.must(t, "GET", "/api/"+kind+in, nil)
			for _, v := range list {
				rows, _ := v.([]any)
				for _, row := range rows {
					row := row.(map[string]any)
					for _, k := range slices.Sorted(maps.Keys(row)) {
						if !strings.HasSuffix(k, "_at") && k != "uses" && !strings.HasPrefix(k, "last_") && !strings.HasPrefix(k, "active") && !strings.HasPrefix(k, "next_") && !strings.HasPrefix(k, "fire") {
							out[fmt.Sprint(kind, " ", row["id"], " ", k)] = fmt.Sprint(row[k])
						}
					}
				}
			}
		}
		return out
	}
	same := func(what string, want map[string]string) {
		t.Helper()
		got := stored()
		for _, k := range slices.Sorted(maps.Keys(got)) {
			if got[k] != want[k] {
				t.Errorf("%s: %s is %q, was %q", what, k, got[k], want[k])
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d values, were %d", what, len(got), len(want))
		}
	}
	before := stored()
	t.Logf("%d stored values", len(before))
	if first != bin {
		stop()
		s.serve(t, bin)
		same("after the upgrade", before)
	}
	state := func(id string) string {
		t.Helper()
		return fmt.Sprint(s.must(t, "GET", "/api/tasks/"+id, nil)["sandbox_state"])
	}
	queue := func(title string) string {
		t.Helper()
		id := fmt.Sprint(s.must(t, "POST", "/api/tasks", map[string]any{"title": title, "prompt": "Say where you are.",
			"project_id": s.project, "agent_kind": "claude", "worktree": true, "autostart": false})["id"])
		s.mu.Lock()
		s.stubs[id] = &modelstub.Server{Steps: where}
		s.mu.Unlock()
		return id
	}
	ran := func(id string) map[string]string {
		t.Helper()
		s.mu.Lock()
		stub := s.stubs[id]
		s.mu.Unlock()
		n := len(stub.Requests())
		s.settle(t, id, func() bool { return len(stub.Requests()) >= max(n, 2) && len(stub.Results()) >= 1 })
		return liveLines(strings.Join(stub.Results(), "\n"))
	}

	// A task that runs when the project moves, and one that waits.
	running, _ := s.start(t, "claude", "ask", where)
	got := ran(running)
	if got["home"] != s.person || state(running) != "off" {
		t.Fatalf("outside the sandbox: home %q, state %s", got["home"], state(running))
	}
	agent := got["token"]
	waiting := queue("waits")

	move := "/api/projects/" + s.project + "/sandbox/move"
	closed := func(token string) {
		t.Helper()
		for _, c := range [][3]string{{"GET", move + "?to=sandbox", ""}, {"GET", move + "?to=outside", ""}, {"GET", move + "s", ""},
			{"POST", move, `{"to":"sandbox","revision":"x"}`}, {"POST", move, `{"to":"outside","revision":"x","reason":"mine"}`},
			{"POST", move, `{"to":"back","revision":"x"}`}, {"PUT", "/api/projects/" + s.project + "/sandbox", `{"hosts":["example.org"]}`}} {
			req, _ := http.NewRequest(c[0], s.base+c[1], strings.NewReader(c[2]))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if token == "" || resp.StatusCode != http.StatusForbidden {
				t.Errorf("an agent: %s %s %s = %d", c[0], c[1], c[2], resp.StatusCode)
			}
		}
	}
	closed(agent)
	// The project's own settings are no way around: whatever the answer, its
	// state stays.
	req, _ := http.NewRequest("PATCH", s.base+"/api/projects/"+s.project, strings.NewReader(`{"sandbox":true,"sandbox_exception":{"reason":"mine"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+agent)
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("an agent's PATCH of the project: %d", resp.StatusCode)
		_ = resp.Body.Close()
	}
	same("after an agent tried", before)

	plan := s.must(t, "GET", move+"?to=sandbox", nil)
	same("after the preview", before)
	if plan["blocked"] != false || fmt.Sprint(plan["queued"], plan["live"]) != "1 1" {
		t.Errorf("preview: blocked %v, queued %v, live %v, engine %v", plan["blocked"], plan["queued"], plan["live"], plan["engine"])
	}
	// choose says read_only for each row that needs a mode.
	choose := func(plan map[string]any) (out []map[string]any) {
		for _, c := range plan["changes"].([]any) {
			if c := c.(map[string]any); c["choose"] == true {
				out = append(out, map[string]any{"kind": c["kind"], "id": c["id"], "mode": "read_only"})
			}
		}
		return out
	}
	if n := len(choose(plan)); n != 2 {
		t.Errorf("%d rows to choose for, want the schedule and the trigger", n)
	}
	if out, code := s.call(t, "POST", move, map[string]any{"to": "sandbox", "revision": plan["revision"]}); code != http.StatusBadRequest {
		t.Errorf("without a choice: %d %v", code, out)
	}
	// Somebody edits a row between the preview and the move.
	edited := "/api/templates/" + ids["template edit"]
	s.must(t, "PATCH", edited, map[string]any{"permission_mode": "full"})
	if out, code := s.call(t, "POST", move, map[string]any{"to": "sandbox", "revision": plan["revision"], "choices": choose(plan)}); code != http.StatusConflict {
		t.Errorf("after a change: %d %v", code, out)
	}
	s.must(t, "PATCH", edited, map[string]any{"permission_mode": "edit"})
	same("after a refused move", before)

	plan = s.must(t, "GET", move+"?to=sandbox", nil)
	s.must(t, "POST", move, map[string]any{"to": "sandbox", "revision": plan["revision"], "choices": choose(plan), "accept_claude_warning": true, "trust": []string{"claude"}})
	moved := stored()
	for name, want := range map[string]string{"cli": "read_only", "edit": "ask", "sandbox": "sandbox", "full": "full"} {
		for _, kind := range []string{"template", "schedule", "trigger"} {
			to := want
			if kind == "template" && name == "cli" {
				to = "ask" // no choice there: a person starts from a template
			}
			if got := moved[kind+"s "+ids[kind+" "+name]+" permission_mode"]; got != to {
				t.Errorf("%s %s became %q, want %s", kind, name, got, to)
			}
		}
	}
	if !strings.Contains(moved["project sandbox_settings"], "docs.example.org") || moved["project sandbox"] != "true" || moved["project permission_mode"] != "ask" {
		t.Errorf("moved: %v, %v, %v", moved["project sandbox"], moved["project permission_mode"], moved["project sandbox_settings"])
	}

	// The running task goes on as it started; the one that waited follows.
	if state(running) != "off" || state(waiting) != "sandbox" {
		t.Errorf("running %s, waiting %s", state(running), state(waiting))
	}
	s.must(t, "POST", "/api/tasks/"+running+"/messages", map[string]any{"text": "Say it again."})
	if got := ran(running); got["home"] != s.person || state(running) != "off" {
		t.Errorf("the running task moved: home %q, state %s", got["home"], state(running))
	}
	s.must(t, "POST", "/api/tasks/"+waiting+"/start", nil)
	if got := ran(waiting); got["home"] == s.person || got["home"] == "" || state(waiting) != "sandbox" {
		t.Errorf("the queued task did not follow: home %q, state %s", got["home"], state(waiting))
	} else {
		closed(got["token"])
	}
	for _, c := range [][2]string{{"schedules", ids["schedule cli"]}, {"triggers", ids["trigger edit"]}} {
		out := s.must(t, "POST", "/api/"+c[0]+"/"+c[1]+"/run", map[string]any{})
		id := fmt.Sprint(out["task_id"])
		if task, ok := out["task"].(map[string]any); ok {
			id = fmt.Sprint(task["id"])
		} else if out["task_id"] == nil {
			id = fmt.Sprint(out["id"])
		}
		// Nobody waits for these: they are done by themselves.
		task := s.must(t, "GET", "/api/tasks/"+id, nil)
		for end := time.Now().Add(60 * time.Second); task["status"] != "done" && task["status"] != "review"; time.Sleep(300 * time.Millisecond) {
			if task["status"] == "failed" || time.Now().After(end) {
				t.Fatalf("%s: %v, %v\n%s", c[0], task["status"], task["error"], s.screen(t, id))
			}
			task = s.must(t, "GET", "/api/tasks/"+id, nil)
		}
		if want := moved[c[0]+" "+c[1]+" permission_mode"]; task["permission_mode"] != want || task["sandbox_state"] != "sandbox" {
			t.Errorf("%s ran in %v, %v; want %s in the sandbox", c[0], task["permission_mode"], task["sandbox_state"], want)
		}
	}

	back := func() {
		t.Helper()
		plan := s.must(t, "GET", move+"?to=back", nil)
		s.must(t, "POST", move, map[string]any{"to": "back", "revision": plan["revision"]})
	}
	back()
	same("after going back", before)

	// The exception: it shows on what it covers, and ends with a move.
	covered := queue("covered")
	plan = s.must(t, "GET", move+"?to=outside", nil)
	if _, code := s.call(t, "POST", move, map[string]any{"to": "outside", "revision": plan["revision"]}); code != http.StatusBadRequest {
		t.Errorf("an exception without a reason: %d", code)
	}
	s.must(t, "POST", move, map[string]any{"to": "outside", "revision": plan["revision"], "reason": "the graphics card"})
	s.must(t, "POST", "/api/tasks/"+covered+"/start", nil)
	if got := ran(covered); got["home"] != s.person {
		t.Errorf("the exception runs in %q", got["home"])
	}
	why, _ := s.must(t, "GET", "/api/tasks/"+covered, nil)["sandbox_exception"].(map[string]any)
	if state(covered) != "outside" || why["reason"] != "the graphics card" {
		t.Errorf("the exception on its task: %s, %v", state(covered), why)
	}
	plan = s.must(t, "GET", move+"?to=sandbox", nil)
	s.must(t, "POST", move, map[string]any{"to": "sandbox", "revision": plan["revision"], "choices": choose(plan)})
	if state(covered) != "outside" {
		t.Error("a task that ran under the exception no longer says so")
	}
	back()
	if got := s.must(t, "GET", "/api/projects/"+s.project, nil)["sandbox_exception"]; got == nil {
		t.Error("going back lost the exception")
	}
}
