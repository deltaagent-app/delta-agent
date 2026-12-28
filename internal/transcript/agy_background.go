package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Antigravity CLI logs background work across three record types:
//
//   - PLANNER_RESPONSE lists tool_calls in order; the following GENERIC
//     records answer them in the same order.
//   - A backgrounded tool (run_command, schedule, run_workflow) logs a
//     GENERIC record with status "RUNNING" whose content starts with
//     "Tool is running as a background task with task id: <id>" and a
//     "Task Description:" line. invoke_subagent logs status "DONE" with
//     "Created the following subagent:" and a JSON object holding
//     conversationId.
//   - Completion and cancellation arrive either as a SYSTEM_MESSAGE record
//     ("[Message] ... sender=<id> ... content=..."), or as a GENERIC result
//     for manage_task (kill) or manage_subagents (kill / kill_all).
//     "Background command is still running after ..." timeout notices leave
//     the job running. Recurring cron schedules keep running when they fire
//     (unless maxIterations is reached), whereas one-shot timers end when
//     they fire, when their TimerCondition matches a SYSTEM_MESSAGE, or at
//     their duration.
//
// The compact fallback log (transcript.jsonl) encodes tool argument values as
// JSON strings; agyArgsMap unwraps them when it sees that shape.
type agyBackground struct {
	backgroundTracker
	pending     []agyBackgroundCall
	tasks       map[string]agyBackgroundTask
	agents      map[string]struct{}
	hasLastStep bool
	lastStep    int
}

type agyBackgroundCall struct {
	name            string
	command         string
	description     string
	action          string
	taskID          string
	conversationIDs []string
	cron            string
	durationSeconds int64
	maxIterations   int64
	prompt          string
	timerCondition  string
}

type agyBackgroundTask struct {
	isTimer        bool
	isCron         bool
	timerCondition string
	maxIterations  int64
	fires          int64
}

var (
	agyCreatedAtLinePattern  = regexp.MustCompile(`^Created At:[^\n]*\n`)
	agyCompletedAtPattern    = regexp.MustCompile(`^Completed At:[^\n]*\n`)
	agyTaskIDPattern         = regexp.MustCompile(`^Tool is running as a background task with task id:\s*([^\s]+)`)
	agyTaskDescPattern       = regexp.MustCompile(`(?m)^Task Description:\s*(.+?)\s*$`)
	agyTaskCancelledPattern  = regexp.MustCompile(`Task "([^"]+)" cancel+ed\.`)
	agyCreatedSubagentHeader = "Created the following subagent:"
	agySenderPattern         = regexp.MustCompile(`(?:^|\s)sender=([^\s]+)`)
	agyContentMarker         = "content="
	agySystemOpenTag         = "<SYSTEM_MESSAGE>"
	agySystemCloseTag        = "</SYSTEM_MESSAGE>"
	agyMessagePrefix         = "[Message] "
)

// observe feeds one decoded transcript record to the tracker.
func (b *agyBackground) observe(rec agyRecord, at time.Time) {
	switch rec.Type {
	case "USER_INPUT":
		if rec.Status == "" || rec.Status == "DONE" {
			b.pending = nil
			b.hasLastStep = false
		}
	case "PLANNER_RESPONSE":
		if rec.Status != "" && rec.Status != "DONE" {
			return
		}
		calls := make([]agyBackgroundCall, len(rec.ToolCalls))
		for i, tc := range rec.ToolCalls {
			calls[i] = parseAgyBackgroundCall(tc)
		}
		b.pending = calls
		b.hasLastStep = false
	case "GENERIC":
		b.observeGeneric(rec, at)
	case "SYSTEM_MESSAGE":
		if rec.Status == "" || rec.Status == "DONE" {
			b.observeSystemMessage(rec.Content)
		}
	}
}

func (b *agyBackground) observeGeneric(rec agyRecord, at time.Time) {
	var call agyBackgroundCall
	if !b.hasLastStep || rec.StepIndex == nil || *rec.StepIndex != b.lastStep {
		if len(b.pending) > 0 {
			call = b.pending[0]
			b.pending = b.pending[1:]
		}
		if rec.StepIndex != nil {
			b.hasLastStep = true
			b.lastStep = *rec.StepIndex
		}
	}
	if rec.Status != "" && rec.Status != "DONE" && rec.Status != "RUNNING" {
		return
	}

	content := strings.ReplaceAll(rec.Content, "\r\n", "\n")
	if b.observeTaskStart(call, rec.Status, content, at) {
		return
	}
	if rec.Status == "RUNNING" {
		return
	}
	switch call.name {
	case "invoke_subagent":
		b.observeSubagentStart(call, content, at)
	case "manage_task":
		if call.action == "kill" {
			for _, m := range agyTaskCancelledPattern.FindAllStringSubmatch(content, -1) {
				b.endTask(m[1])
			}
		}
	case "manage_subagents":
		if !strings.Contains(content, "Successfully killed") {
			return
		}
		switch call.action {
		case "kill":
			for _, id := range call.conversationIDs {
				b.endAgent(id)
			}
		case "kill_all":
			for id := range b.agents {
				b.endAgent(id)
			}
		}
	}
}

// observeTaskStart starts a job when content begins with agy's background-task
// banner (after an optional Created At header line). Anchoring at the top
// prevents command output that quotes a transcript from spawning phantom jobs.
func (b *agyBackground) observeTaskStart(call agyBackgroundCall, status, content string, at time.Time) bool {
	body := agyCreatedAtLinePattern.ReplaceAllString(content, "")
	if status != "RUNNING" {
		switch call.name {
		case "run_command", "schedule", "run_workflow":
		default:
			return false
		}
		if agyCompletedAtPattern.MatchString(body) {
			return false
		}
	}
	m := agyTaskIDPattern.FindStringSubmatch(body)
	if m == nil {
		return false
	}
	id := strings.TrimSpace(m[1])
	if id == "" || b.known(id) {
		return true
	}
	desc := ""
	if dm := agyTaskDescPattern.FindStringSubmatch(body); dm != nil {
		desc = strings.TrimSpace(dm[1])
	}

	var (
		job     = model.BackgroundJob{ID: id, StartedAt: at}
		meta    agyBackgroundTask
		expires time.Time
	)
	switch call.name {
	case "run_command":
		job.Kind = model.BackgroundShell
		job.Command = call.command
		if job.Command == "" {
			job.Command = desc
		}
		job.Description = call.description
	case "schedule":
		job.Kind = model.BackgroundMonitor
		job.Description = desc
		if job.Description == "" {
			job.Description = formatAgyScheduleDescription(call)
		}
		if call.cron != "" || strings.HasPrefix(desc, "Cron:") {
			meta.isCron = true
			meta.maxIterations = call.maxIterations
		} else {
			meta.isTimer = true
			meta.timerCondition = call.timerCondition
			if call.durationSeconds > 0 {
				expires = at.Add(time.Duration(call.durationSeconds) * time.Second)
			}
		}
	case "run_workflow":
		job.Kind = model.BackgroundAgent
		job.Description = call.description
		if job.Description == "" {
			job.Description = desc
		}
	default:
		if strings.HasPrefix(desc, "Timer:") || strings.HasPrefix(desc, "Cron:") {
			job.Kind = model.BackgroundMonitor
			job.Description = desc
			if strings.HasPrefix(desc, "Cron:") {
				meta.isCron = true
			} else {
				meta.isTimer = true
			}
		} else {
			job.Kind = model.BackgroundShell
			job.Command = desc
		}
	}

	b.start(job, expires)
	if meta.isTimer || meta.isCron {
		if b.tasks == nil {
			b.tasks = make(map[string]agyBackgroundTask)
		}
		b.tasks[id] = meta
	}
	return true
}

func (b *agyBackground) observeSubagentStart(call agyBackgroundCall, content string, at time.Time) {
	body := agyCreatedAtLinePattern.ReplaceAllString(content, "")
	body = agyCompletedAtPattern.ReplaceAllString(body, "")
	if !strings.HasPrefix(body, agyCreatedSubagentHeader) {
		return
	}
	rest := strings.TrimSpace(strings.TrimPrefix(body, agyCreatedSubagentHeader))
	if rest == "" || rest[0] != '{' {
		return
	}
	var payload struct {
		ConversationID string `json:"conversationId"`
	}
	dec := json.NewDecoder(strings.NewReader(rest))
	if err := dec.Decode(&payload); err != nil {
		return
	}
	id := strings.TrimSpace(payload.ConversationID)
	if id == "" || b.known(id) {
		return
	}
	b.start(model.BackgroundJob{
		ID:          id,
		Kind:        model.BackgroundAgent,
		Description: call.description,
		StartedAt:   at,
	}, time.Time{})
	if b.agents == nil {
		b.agents = make(map[string]struct{})
	}
	b.agents[id] = struct{}{}
}

func (b *agyBackground) observeSystemMessage(raw string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	for _, msg := range parseAgySystemMessages(normalized) {
		sender := strings.TrimSpace(msg.sender)
		if sender == "" {
			continue
		}
		// Any incoming system message cancels timers waiting on "any" or on
		// this sender.
		for id, meta := range b.tasks {
			if !meta.isTimer || id == sender {
				continue
			}
			if meta.timerCondition == "any" || (meta.timerCondition != "" && meta.timerCondition != "never" && meta.timerCondition == sender) {
				b.endTask(id)
			}
		}

		if meta, ok := b.tasks[sender]; ok {
			switch {
			case meta.isTimer:
				b.endTask(sender)
			case meta.isCron:
				if agyTaskEndNotice(sender, msg.content) {
					b.endTask(sender)
				} else if !strings.HasPrefix(msg.content, "Background command is still running") {
					meta.fires++
					if meta.maxIterations > 0 && meta.fires >= meta.maxIterations {
						b.endTask(sender)
					} else {
						b.tasks[sender] = meta
					}
				}
			}
			continue
		}
		if _, ok := b.agents[sender]; ok {
			b.endAgent(sender)
			continue
		}
		// Also record terminal notices whose start was not seen yet, so a
		// later/out-of-order start record cannot resurrect the job.
		if agyTaskEndNotice(sender, msg.content) {
			b.endTask(sender)
		}
	}
}

func (b *agyBackground) endTask(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	delete(b.tasks, id)
	b.end(id)
}

func (b *agyBackground) endAgent(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	delete(b.agents, id)
	b.end(id)
}

func (b *agyBackground) resetAll() {
	b.reset()
	b.pending = nil
	b.tasks = nil
	b.agents = nil
	b.hasLastStep = false
	b.lastStep = 0
}

type agySystemMsg struct {
	sender  string
	content string
}

// parseAgySystemMessages extracts [Message] blocks wrapped in
// <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE>.
func parseAgySystemMessages(text string) []agySystemMsg {
	var out []agySystemMsg
	rest := text
	for {
		openIdx := strings.Index(rest, agySystemOpenTag)
		if openIdx < 0 {
			break
		}
		afterOpen := rest[openIdx+len(agySystemOpenTag):]
		// Skip prose mentions of <SYSTEM_MESSAGE> in agy's preamble sentence.
		trimmed := strings.TrimLeft(afterOpen, " \t\r\n")
		if !strings.HasPrefix(trimmed, agyMessagePrefix) {
			rest = afterOpen
			continue
		}
		closeIdx := strings.Index(trimmed, "\n"+agySystemCloseTag)
		var block string
		if closeIdx >= 0 {
			block = trimmed[:closeIdx]
			rest = trimmed[closeIdx+len("\n"+agySystemCloseTag):]
		} else {
			closeIdx = strings.Index(trimmed, agySystemCloseTag)
			if closeIdx < 0 {
				break
			}
			block = trimmed[:closeIdx]
			rest = trimmed[closeIdx+len(agySystemCloseTag):]
		}
		line := strings.TrimPrefix(strings.TrimSpace(block), agyMessagePrefix)
		ci := strings.Index(line, agyContentMarker)
		if ci < 0 {
			continue
		}
		header := line[:ci]
		sm := agySenderPattern.FindStringSubmatch(header)
		if sm == nil {
			continue
		}
		out = append(out, agySystemMsg{
			sender:  sm[1],
			content: strings.TrimSpace(line[ci+len(agyContentMarker):]),
		})
	}
	return out
}

// agyTaskEndNotice reports whether content is agy's terminal notice for task
// id: finished, canceled/cancelled, failed, errored, or terminated.
// NotificationTimeoutSeconds alerts ("Background command is still running")
// return false.
func agyTaskEndNotice(id, content string) bool {
	prefix := `Task id "` + id + `" `
	if !strings.HasPrefix(content, prefix) {
		return false
	}
	rest := content[len(prefix):]
	for _, verb := range []string{
		"finished",
		"was canceled",
		"was cancelled",
		"failed",
		"errored",
		"terminated",
	} {
		if strings.HasPrefix(rest, verb) {
			return true
		}
	}
	return false
}

func formatAgyScheduleDescription(call agyBackgroundCall) string {
	var parts []string
	if call.cron != "" {
		parts = append(parts, "Cron: "+call.cron)
	} else if call.durationSeconds > 0 {
		parts = append(parts, fmt.Sprintf("Timer: %s", time.Duration(call.durationSeconds)*time.Second))
	}
	if call.prompt != "" {
		parts = append(parts, "Prompt: "+call.prompt)
	}
	return strings.Join(parts, ", ")
}

func parseAgyBackgroundCall(tc agyToolCall) agyBackgroundCall {
	name := strings.TrimSpace(tc.Name)
	call := agyBackgroundCall{name: name}
	switch name {
	case "run_command", "schedule", "invoke_subagent", "manage_task", "manage_subagents", "run_workflow":
	default:
		return call
	}
	args := agyArgsMap(tc.Args)
	if len(args) == 0 {
		return call
	}
	switch name {
	case "run_command":
		call.command = strings.TrimSpace(agyArgString(args["CommandLine"]))
		call.description = strings.TrimSpace(agyArgString(args["toolSummary"]))
	case "schedule":
		call.cron = strings.TrimSpace(agyArgString(args["CronExpression"]))
		call.durationSeconds = agyArgInt64(args["DurationSeconds"])
		call.maxIterations = agyArgInt64(args["MaxIterations"])
		call.prompt = strings.TrimSpace(agyArgString(args["Prompt"]))
		call.timerCondition = strings.TrimSpace(agyArgString(args["TimerCondition"]))
	case "invoke_subagent":
		call.description = strings.TrimSpace(agyArgString(args["Role"]))
		if call.description == "" {
			call.description = strings.TrimSpace(agyArgString(args["TypeName"]))
		}
	case "manage_task":
		call.action = strings.TrimSpace(agyArgString(args["Action"]))
		call.taskID = strings.TrimSpace(agyArgString(args["TaskId"]))
	case "manage_subagents":
		call.action = strings.TrimSpace(agyArgString(args["Action"]))
		call.conversationIDs = agyArgStringSlice(args["ConversationIds"])
	case "run_workflow":
		call.description = strings.TrimSpace(agyArgString(args["Description"]))
		if call.description == "" {
			call.description = strings.TrimSpace(agyArgString(args["ScriptPath"]))
		}
	}
	return call
}

// agyArgsMap decodes a tool call's args object. When it comes from the
// compact transcript (every value encoded as a JSON string), each field is
// unwrapped once for values that decode to the expected JSON type so callers
// see the same JSON values as transcript_full.jsonl.
func agyArgsMap(raw json.RawMessage) map[string]json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	// Any raw non-string JSON value (number, bool, array, object) proves the
	// record came from transcript_full.jsonl, not the compact log.
	compact := false
	for _, v := range m {
		tv := bytes.TrimSpace(v)
		if len(tv) == 0 || tv[0] != '"' {
			return m
		}
		if agyDoubleQuotedString(jsonString(tv)) {
			compact = true
		}
	}
	if !compact {
		return m
	}
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		s := jsonString(v)
		if s != "" && json.Valid([]byte(s)) {
			out[k] = json.RawMessage(s)
		} else {
			out[k] = v
		}
	}
	return out
}

// agyDoubleQuotedString reports whether s is a single JSON string literal,
// matching how agy's compact transcript.jsonl encodes string arguments.
func agyDoubleQuotedString(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	var unwrapped string
	return json.Unmarshal([]byte(s), &unwrapped) == nil
}

func agyArgString(raw json.RawMessage) string {
	return jsonString(raw)
}

func agyArgInt64(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	if s := jsonString(raw); s != "" {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return parsed
		}
	}
	return 0
}

func agyArgStringSlice(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var out []string
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	if s := jsonString(raw); s != "" {
		if json.Unmarshal([]byte(s), &out) == nil {
			return out
		}
	}
	return nil
}
