package transcript

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/pricing"
)

// codexServer stands in for `codex app-server`: it answers the requests that
// open a turn and then says lines, one of which may wait for an answer.
type codexServer struct {
	thread map[string]any // the answer to thread/start; nil is an isolated one
	refuse string         // a method it answers with an error
	lines  []string       // after turn/start
	hangUp bool           // end the stream after the lines

	asked   []map[string]any // what it was sent
	answers []map[string]any // to its own requests
}

func appNote(method string, params any) string {
	b, _ := json.Marshal(map[string]any{"method": method, "params": params})
	return string(b)
}

func appAsk(id int, method string, params any) string {
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	return string(b)
}

func appItem(state, kind, text string) string {
	return appNote("item/"+state, map[string]any{"item": map[string]any{"type": kind, "text": text}})
}

func appDelta(text string) string {
	return appNote("item/agentMessage/delta", map[string]any{"delta": text})
}

func appUsage(total, last [3]int64) string {
	of := func(t [3]int64) map[string]int64 {
		return map[string]int64{"inputTokens": t[0], "cachedInputTokens": t[1], "outputTokens": t[2], "totalTokens": t[0] + t[2]}
	}
	return appNote("thread/tokenUsage/updated", map[string]any{"tokenUsage": map[string]any{"total": of(total), "last": of(last)}})
}

func appDone(status, info string) string {
	turn := map[string]any{"status": status}
	if info != "" {
		turn["error"] = map[string]any{"message": "private words", "codexErrorInfo": json.RawMessage(info)}
	}
	return appNote("turn/completed", map[string]any{"turn": turn})
}

// run has c write a reply with the server.
func (s *codexServer) run(t *testing.T, c CodexChat) (string, float64, error) {
	t.Helper()
	fromCodex, codexOut := io.Pipe()
	codexIn, toCodex := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer codexOut.Close()
		in := bufio.NewScanner(codexIn)
		in.Buffer(nil, 1<<20)
		next := func() map[string]any {
			for in.Scan() {
				var m map[string]any
				_ = json.Unmarshal(in.Bytes(), &m)
				if m["method"] != "initialized" {
					return m
				}
			}
			return nil
		}
		say := func(line string) { _, _ = io.WriteString(codexOut, line+"\n") }
		for range 3 {
			m := next()
			if m == nil {
				return
			}
			s.asked = append(s.asked, m)
			var result any = map[string]any{}
			if m["method"] == "thread/start" {
				result = s.thread
				if s.thread == nil {
					params, _ := m["params"].(map[string]any)
					result = map[string]any{"isolatedDynamicTools": true, "instructionSources": []string{}, "model": cmp.Or(params["model"], any("gpt-5.6-luna")), "thread": map[string]string{"id": "t"}}
				}
			}
			answer := map[string]any{"id": m["id"], "result": result}
			if m["method"] == s.refuse {
				answer = map[string]any{"id": m["id"], "error": map[string]any{"code": -1, "message": "private words"}}
			}
			b, _ := json.Marshal(answer)
			say(string(b))
		}
		for _, line := range s.lines {
			say(line)
			var m map[string]any
			if _ = json.Unmarshal([]byte(line), &m); m["id"] != nil {
				s.answers = append(s.answers, next())
			}
		}
		if !s.hangUp {
			_, _ = io.Copy(io.Discard, codexIn)
		}
	}()
	c.Base, c.Developer, c.Limit = "base", "developer", 1000
	if c.Input == "" {
		c.Input = "hello"
	}
	reply, usage, err := c.Write(fromCodex, toCodex)
	_ = toCodex.Close()
	_ = fromCodex.Close()
	<-done
	if usage == nil {
		return reply, -1, err
	}
	return reply, usage.CostUSD, err
}

func TestCodexChat(t *testing.T) {
	var drafts, models []string
	var called string
	s := &codexServer{lines: []string{
		appNote("thread/started", map[string]any{}),
		appItem("started", "userMessage", ""),
		appItem("started", "agentMessage", ""), appDelta("Let me look."), appItem("completed", "agentMessage", "Let me look."),
		appItem("started", "dynamicToolCall", ""),
		appAsk(0, "item/tool/call", map[string]any{"tool": "list_projects", "namespace": nil, "arguments": map[string]any{"q": "a"}, "callId": "c"}),
		appItem("completed", "dynamicToolCall", ""),
		appUsage([3]int64{100, 40, 20}, [3]int64{100, 40, 20}),
		appItem("started", "reasoning", ""),
		appItem("started", "agentMessage", ""), appDelta("It is "), appDelta("Atlas."), appItem("completed", "agentMessage", "It is Atlas."),
		appUsage([3]int64{300, 140, 50}, [3]int64{200, 100, 30}),
		appDone("completed", ""),
	}}
	tool := CodexTool{Name: "list_projects", Description: "Lists them.", InputSchema: map[string]any{"type": "object"}}
	reply, _, err := s.run(t, CodexChat{Model: "gpt-5.6-luna", Effort: "low", Tools: []CodexTool{tool},
		Call: func(name string, input json.RawMessage) (string, bool) {
			called = name + string(input)
			return "Atlas", false
		},
		Began: func(m string) { models = append(models, m) },
		Emit:  func(d string) { drafts = append(drafts, d) },
	})
	if err != nil || reply != "It is Atlas." {
		t.Fatalf("%q %v", reply, err)
	}
	if want := []string{"Let me look.", "It is ", "It is Atlas."}; !slices.Equal(drafts, want) {
		t.Errorf("drafts %q", drafts)
	}
	if called != `list_projects{"q":"a"}` || !slices.Equal(models, []string{"gpt-5.6-luna"}) {
		t.Errorf("called %s on %v", called, models)
	}
	if got := fmt.Sprint(s.answers[0]["id"], s.answers[0]["result"]); got != "0 map[contentItems:[map[text:Atlas type:inputText]] success:true]" {
		t.Errorf("answered %s", got)
	}

	// The conditions the thread is safe under.
	start, _ := s.asked[1]["params"].(map[string]any)
	for key, want := range map[string]string{
		"isolatedDynamicTools": "true", "ephemeral": "true", "environments": "[]", "approvalPolicy": `"never"`, "sandbox": `"read-only"`,
		"baseInstructions": `"base"`, "developerInstructions": `"developer"`, "model": `"gpt-5.6-luna"`,
		"dynamicTools": `[{"description":"Lists them.","inputSchema":{"type":"object"},"name":"list_projects","type":"function"}]`,
	} {
		if b, _ := json.Marshal(start[key]); string(b) != want {
			t.Errorf("%s is %s, not %s", key, b, want)
		}
	}
	if turn, _ := s.asked[2]["params"].(map[string]any); turn["effort"] != "low" || turn["threadId"] != "t" {
		t.Errorf("turn %v", turn)
	}
}

// A thread that is not confirmed to be isolated gets no turn, and one that
// does something else after all is ended.
func TestCodexChatNotIsolated(t *testing.T) {
	isolated := func(change func(map[string]any)) map[string]any {
		m := map[string]any{"isolatedDynamicTools": true, "instructionSources": []string{}, "model": "gpt-5.6-luna", "thread": map[string]string{"id": "t"}}
		change(m)
		return m
	}
	for name, thread := range map[string]map[string]any{
		"not repeated": isolated(func(m map[string]any) { delete(m, "isolatedDynamicTools") }),
		"false":        isolated(func(m map[string]any) { m["isolatedDynamicTools"] = false }),
		"own files":    isolated(func(m map[string]any) { m["instructionSources"] = []string{"/chat/AGENTS.md"} }),
	} {
		s := &codexServer{thread: thread, hangUp: true}
		_, cost, err := s.run(t, CodexChat{Began: func(string) { t.Errorf("%s: it began", name) }})
		if !errors.Is(err, ErrCodexSurface) || !errors.Is(err, ErrCodexStream) || len(s.asked) != 2 || cost != -1 {
			t.Errorf("%s: %v after %d requests, cost %v", name, err, len(s.asked), cost)
		}
	}
	tool := []CodexTool{{Name: "list_projects"}}
	for name, line := range map[string]string{
		"a command":           appItem("started", "commandExecution", ""),
		"a web search":        appItem("started", "webSearch", ""),
		"a finished one":      appItem("completed", "fileChange", ""),
		"an approval":         appAsk(7, "item/commandExecution/requestApproval", map[string]any{}),
		"a refresh":           appAsk(7, "account/chatgptAuthTokens/refresh", map[string]any{}),
		"another tool":        appAsk(7, "item/tool/call", map[string]any{"tool": "exec"}),
		"another's namespace": appAsk(7, "item/tool/call", map[string]any{"tool": "list_projects", "namespace": "mcp"}),
	} {
		s := &codexServer{lines: []string{line}}
		reply, _, err := s.run(t, CodexChat{Tools: tool, Call: func(string, json.RawMessage) (string, bool) {
			t.Errorf("%s: a tool ran", name)
			return "", false
		}})
		if !errors.Is(err, ErrCodexSurface) || reply != "" {
			t.Errorf("%s: %q %v", name, reply, err)
		}
		if len(s.answers) > 0 && s.answers[0]["error"] == nil {
			t.Errorf("%s was answered %v", name, s.answers[0])
		}
	}
}

// How a turn that gives no reply is told apart. Codex's own words can quote
// the conversation and are in no error.
func TestCodexChatFails(t *testing.T) {
	for name, c := range map[string]struct {
		server codexServer
		want   error
	}{
		"refused start":   {codexServer{refuse: "thread/start"}, ErrCodexStream},
		"refused turn":    {codexServer{refuse: "turn/start"}, ErrCodexStream},
		"ends":            {codexServer{hangUp: true, lines: []string{appDelta("Half")}}, ErrCodexStream},
		"no JSON":         {codexServer{lines: []string{"private words"}}, ErrCodexStream},
		"no reply":        {codexServer{lines: []string{appDone("completed", "")}}, ErrCodexStream},
		"too long":        {codexServer{lines: []string{appDelta(strings.Repeat("x", 1001))}}, ErrCodexStream},
		"interrupted":     {codexServer{lines: []string{appItem("completed", "agentMessage", "Half"), appDone("interrupted", "")}}, ErrCodexStream},
		"signed out":      {codexServer{lines: []string{appDone("failed", `"unauthorized"`)}}, ErrCodexSignIn},
		"no usage left":   {codexServer{lines: []string{appDone("failed", `"usageLimitExceeded"`)}}, ErrCodexLimit},
		"another failure": {codexServer{lines: []string{appDone("failed", `{"httpConnectionFailed":{"httpStatusCode":500}}`)}}, ErrCodexStream},
	} {
		reply, _, err := c.server.run(t, CodexChat{})
		if !errors.Is(err, c.want) || reply != "" || errors.Is(err, ErrCodexSurface) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %q %v", name, reply, err)
		}
	}
	_, _, err := CodexChat{}.Write(strings.NewReader(""), io.Discard)
	if !errors.Is(err, ErrCodexNoThread) || errors.Is(err, ErrCodexStream) {
		t.Errorf("never began: %v", err)
	}
}

// Codex reports tokens and no cost, and repeats the last report for a turn
// that was stopped.
func TestCodexChatCost(t *testing.T) {
	prices := testPrices(t, codexTestPrices)
	price, ok := CodexPrice(prices, "", "model-b")
	if !ok {
		t.Fatal("no price")
	}
	first := price.Cost(pricing.Tokens{Input: 60_000, CacheRead: 40_000, Output: 2_000}, 100_000)
	second := price.Cost(pricing.Tokens{Input: 100_000, CacheRead: 100_000, Output: 3_000}, 200_000)
	one, both := appUsage([3]int64{100_000, 40_000, 2_000}, [3]int64{100_000, 40_000, 2_000}), appUsage([3]int64{300_000, 140_000, 5_000}, [3]int64{200_000, 100_000, 3_000})
	said := appItem("completed", "agentMessage", "Atlas")
	for name, c := range map[string]struct {
		lines []string
		want  float64
	}{
		"two calls":               {[]string{one, said, both, appDone("completed", "")}, first + second},
		"repeated":                {[]string{one, one, said, both, both, appDone("completed", "")}, first + second},
		"stopped between calls":   {[]string{said, one, one, appDone("interrupted", "")}, first},
		"failed before an answer": {[]string{appDone("failed", `"unauthorized"`)}, -1},
		// By the call's own prompt, not by the thread's total.
		"a long prompt": {[]string{one, said, appUsage([3]int64{400_000, 40_000, 3_000}, [3]int64{300_000, 0, 1_000}), appDone("completed", "")},
			first + price.Cost(pricing.Tokens{Input: 300_000, Output: 1_000}, 300_000)},
		"rerouted": {[]string{appNote("model/rerouted", map[string]string{"fromModel": "model-b", "toModel": "model-a"}), one, said, appDone("completed", "")},
			(60_000*2 + 40_000*0.5 + 2_000*10) / 1e6},
		// Never free: at the price of the model that was asked for.
		"rerouted to one without a price": {[]string{appNote("model/rerouted", map[string]string{"toModel": "brand-new"}), one, said, appDone("completed", "")}, first},
		// What the call in flight had been sent is at least what the one
		// before it was.
		"stopped in a call": {[]string{one, appItem("started", "agentMessage", ""), appDelta(strings.Repeat("word", 100)), one, appDone("interrupted", "")},
			first + price.Cost(pricing.Tokens{Input: 100_000, Output: 100}, 100_000)},
	} {
		_, got, _ := (&codexServer{lines: c.lines}).run(t, CodexChat{Model: "model-b", Prices: prices})
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s cost %v, not %v", name, got, c.want)
		}
	}
	// Cut off in its first call: nothing was reported, the prompt was sent.
	_, got, _ := (&codexServer{hangUp: true, lines: []string{appDelta("Half")}}).run(t, CodexChat{Model: "model-b", Prices: prices, Input: strings.Repeat("word", 50_000)})
	if low := price.Cost(pricing.Tokens{Input: 50_000}, 50_000); got < low || got > low*1.01 {
		t.Errorf("a first call cut off cost %v, not about %v", got, low)
	}
}
