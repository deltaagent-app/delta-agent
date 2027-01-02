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
// and on the host again every stored value is as it was.
//
// SANDBOX_LIVE_OLD=<an older delta-agent binary> has that version make and fill
// the database, and then looks at the upgrade as well: nothing differs until the
// move, and the schedules and triggers start the same work. A version that knew
// an exception outside the sandbox makes a second project with one.
// SANDBOX_LIVE_ENGINES=docker, with CONTAINER_LIVE and CONTAINER_LIVE_IMAGE as
// there, takes containers in place of bubblewrap.
//
//	SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxMove ./cmd/delta-agent
func TestLiveSandboxMove(t *testing.T) {
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1 to run the installed agent CLIs against a stand-in model")
	}
	engine := "bubblewrap"
	if only := os.Getenv("SANDBOX_LIVE_ENGINES"); only != "" {
		engine = only
	}
	s := newLiveServer(t, engine)
	if s.real["claude"] == "" {
		t.Skip("claude is not installed")
	}
	bin := filepath.Join(s.dir, "delta-agent")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// On the host Claude uses the person's own home, or in a container the one
	// that tasks share there.
	shared := s.person
	if engine != "bubblewrap" {
		shared = filepath.Join(s.data, "container-home")
	}
	liveWrite(t, filepath.Join(shared, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	where := []modelstub.Step{liveShell(`echo "home $HOME"; echo "token $DELTA_AGENT_TOKEN"`), {Text: "done"}}
	s.rest = &modelstub.Server{Steps: []modelstub.Step{liveShell("sleep 2"), {Text: "done"}}}

	first := bin
	if old := os.Getenv("SANDBOX_LIVE_OLD"); old != "" {
		first = old
	}
	stop := s.serve(t, first)
	create := map[string]any{"name": "Live", "path": s.repo, "permission_mode": "edit"}
	if first == bin {
		create["runs_in"] = "host"
	}
	s.project = fmt.Sprint(s.must(t, "POST", "/api/projects", create)["id"])
	in := "?project_id=" + s.project
	s.must(t, "PATCH", "/api/projects/"+s.project, map[string]any{"permission_mode": "edit"})
	addTo := func(project, repo, kind, name string, body map[string]any) string {
		t.Helper()
		maps.Copy(body, map[string]any{"name": name, "prompt": "Say done.", "agent_kind": "claude", "repo_path": repo, "project_id": project})
		out := s.must(t, "POST", "/api/"+kind+"?project_id="+project, body)
		if inner, ok := out[strings.TrimSuffix(kind, "s")].(map[string]any); ok {
			out = inner
		}
		return fmt.Sprint(out["id"])
	}
	add := func(kind, name string, body map[string]any) string {
		t.Helper()
		return addTo(s.project, s.repo, kind, name, body)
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
		for _, k := range []string{"permission_mode", "unattended_permission_mode", "sandbox", "sandbox_settings", "sandbox_personal"} {
			out["project "+k] = fmt.Sprint(p[k])
		}
		out["project note"] = liveNote(p)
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
	// fires starts the work of a schedule or trigger, and returns the task once
	// that is done by itself.
	fires := func(kind, id string) map[string]any {
		t.Helper()
		out := s.must(t, "POST", "/api/"+kind+"/"+id+"/run", map[string]any{})
		made := fmt.Sprint(out["task_id"])
		if task, ok := out["task"].(map[string]any); ok {
			made = fmt.Sprint(task["id"])
		} else if out["task_id"] == nil {
			made = fmt.Sprint(out["id"])
		}
		task := s.must(t, "GET", "/api/tasks/"+made, nil)
		if task["status"] != "done" {
			// Claude Code asks once whether a repository is trusted.
			s.settle(t, made, func() bool { return true })
		}
		for end := time.Now().Add(60 * time.Second); task["status"] != "done" && task["status"] != "review"; time.Sleep(300 * time.Millisecond) {
			if task["status"] == "failed" || time.Now().After(end) {
				t.Fatalf("%s: %v, %v\n%s", kind, task["status"], task["error"], s.screen(t, made))
			}
			task = s.must(t, "GET", "/api/tasks/"+made, nil)
		}
		return task
	}
	if first != bin {
		// The old build's other state of a project on the host.
		repo := filepath.Join(s.dir, "excepted")
		liveWrite(t, filepath.Join(repo, "README.md"), "# excepted\n", 0o644)
		liveGit(t, repo, "init", "-q", "-b", "main")
		liveGit(t, repo, "add", "-A")
		liveGit(t, repo, "commit", "-qm", "init")
		other := fmt.Sprint(s.must(t, "POST", "/api/projects", map[string]any{"name": "Excepted", "path": repo})["id"])
		schedule := addTo(other, repo, "schedules", "s", map[string]any{"permission_mode": "edit", "interval_minutes": 1440, "enabled": true})
		trigger := addTo(other, repo, "triggers", "g", map[string]any{"permission_mode": "sandbox", "enabled": true})
		var waits string
		note := ""
		if plan, code := s.call(t, "GET", "/api/projects/"+other+"/sandbox/move?to=outside", nil); code == http.StatusOK {
			note = "the graphics card"
			s.must(t, "POST", "/api/projects/"+other+"/sandbox/move", map[string]any{"to": "outside", "revision": plan["revision"], "reason": note})
		} else {
			t.Logf("the older build has no exception: %d", code)
		}
		waits = fmt.Sprint(s.must(t, "POST", "/api/tasks", map[string]any{"title": "waits", "prompt": "Say done.", "project_id": other,
			"agent_kind": "claude", "permission_mode": "full", "worktree": true, "autostart": false})["id"])
		stop()
		s.serve(t, bin)
		same("after the upgrade", before)
		p := s.must(t, "GET", "/api/projects/"+other, nil)
		if p["sandbox"] == true || liveNote(p) != note {
			t.Errorf("the other project after the upgrade: %v, note %q", p["sandbox"], liveNote(p))
		}
		// First the queued task, where a person answers that the folder is trusted.
		if task := s.must(t, "GET", "/api/tasks/"+waits, nil); task["permission_mode"] != "full" || task["sandbox_state"] != "host" || liveNote(task) != note {
			t.Errorf("the queued task after the upgrade: %v, %v, note %q", task["permission_mode"], task["sandbox_state"], liveNote(task))
		}
		s.must(t, "POST", "/api/tasks/"+waits+"/start", nil)
		s.settle(t, waits, func() bool { return true })
		for _, c := range [][3]string{{"schedules", schedule, "edit"}, {"triggers", trigger, "sandbox"}, {"schedules", ids["schedule edit"], "edit"}, {"triggers", ids["trigger cli"], "cli"}} {
			task := fires(c[0], c[1])
			if task["permission_mode"] != c[2] || task["sandbox_state"] != "host" {
				t.Errorf("after the upgrade %s ran in %v, %v; want %s on the host", c[0], task["permission_mode"], task["sandbox_state"], c[2])
			}
			if task["status"] != "done" {
				s.must(t, "POST", "/api/tasks/"+fmt.Sprint(task["id"])+"/done", nil)
			}
		}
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
	if got["home"] != shared || state(running) != "host" {
		t.Fatalf("on the host: home %q, state %s", got["home"], state(running))
	}
	agent := got["token"]
	waiting := queue("waits")

	move := "/api/projects/" + s.project + "/sandbox/move"
	closed := func(token string) {
		t.Helper()
		for _, c := range [][3]string{{"GET", move + "?to=sandbox", ""}, {"GET", move + "?to=host", ""}, {"GET", "/api/projects/places", ""}, {"GET", move + "s", ""},
			{"POST", move, `{"to":"sandbox","revision":"x"}`}, {"POST", move, `{"to":"host","revision":"x","note":"mine"}`},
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
	req, _ := http.NewRequest("PATCH", s.base+"/api/projects/"+s.project, strings.NewReader(`{"sandbox":true,"runs_in":"sandbox","host_note":{"note":"mine"}}`))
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
	if state(running) != "host" || state(waiting) != "sandbox" {
		t.Errorf("running %s, waiting %s", state(running), state(waiting))
	}
	s.must(t, "POST", "/api/tasks/"+running+"/messages", map[string]any{"text": "Say it again."})
	if got := ran(running); got["home"] != shared || state(running) != "host" {
		t.Errorf("the running task moved: home %q, state %s", got["home"], state(running))
	}
	s.must(t, "POST", "/api/tasks/"+waiting+"/start", nil)
	if got := ran(waiting); got["home"] == shared || got["home"] == "" || state(waiting) != "sandbox" {
		t.Errorf("the queued task did not follow: home %q, state %s", got["home"], state(waiting))
	} else {
		closed(got["token"])
	}
	for _, c := range [][2]string{{"schedules", ids["schedule cli"]}, {"triggers", ids["trigger edit"]}} {
		task := fires(c[0], c[1])
		if want := moved[c[0]+" "+c[1]+" permission_mode"]; task["permission_mode"] != want || task["sandbox_state"] != "sandbox" {
			t.Errorf("%s ran in %v, %v; want %s in the sandbox", c[0], task["permission_mode"], task["sandbox_state"], want)
		}
	}

	toHost := func(more map[string]any) {
		t.Helper()
		body := map[string]any{"to": "host", "revision": s.must(t, "GET", move+"?to=host", nil)["revision"]}
		maps.Copy(body, more)
		s.must(t, "POST", move, body)
	}
	toHost(nil)
	same("on the host again", before)

	// The note: it shows on what runs there, and comes back with the host.
	covered := queue("covered")
	toHost(map[string]any{"note": "the graphics card"})
	s.must(t, "POST", "/api/tasks/"+covered+"/start", nil)
	if got := ran(covered); got["home"] != shared {
		t.Errorf("on the host the task runs in %q", got["home"])
	}
	if task := s.must(t, "GET", "/api/tasks/"+covered, nil); state(covered) != "host" || liveNote(task) != "the graphics card" {
		t.Errorf("the note on its task: %s, %q", state(covered), liveNote(task))
	}
	for range 2 {
		plan = s.must(t, "GET", move+"?to=sandbox", nil)
		s.must(t, "POST", move, map[string]any{"to": "sandbox", "revision": plan["revision"], "choices": choose(plan)})
		if state(covered) != "host" {
			t.Error("a task that ran on the host no longer says so")
		}
		toHost(nil)
		if got := liveNote(s.must(t, "GET", "/api/projects/"+s.project, nil)); got != "the graphics card" {
			t.Errorf("the note after a round = %q", got)
		}
	}
}

// liveNote is the note of a project or task on the host, as this version or an
// older one answers it.
func liveNote(of map[string]any) string {
	for _, k := range [][2]string{{"host_note", "note"}, {"sandbox_exception", "reason"}} {
		if note, ok := of[k[0]].(map[string]any); ok {
			return fmt.Sprint(note[k[1]])
		}
	}
	return ""
}
