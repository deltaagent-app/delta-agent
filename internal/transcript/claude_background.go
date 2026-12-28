package transcript

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Claude Code logs background work in three steps. The assistant record holds
// the tool call (Bash with run_in_background, Monitor, or an Agent call), the
// next user record holds its result with the job's id in toolUseResult
// (backgroundTaskId, taskId, or agentId on an async launch), and a
// <task-notification> with a <status> reports that the job ended. A monitor's
// per-event notifications carry no status. TaskStop (and the older KillShell)
// ends a job too, and a monitor that is not persistent stops at its timeout.
//
// Claude can also wake itself (shapes captured with 2.1.358): CronCreate's
// result holds the job's id and nextFireAt, and the job runs until CronDelete,
// a one-shot until it fires; ScheduleWakeup's holds clampedDelaySeconds, the
// delay of the one wake-up it keeps, or stopped. A subagent that finished goes on when
// SendMessage writes to it: the result names it in resumedAgentId, and the
// notification of its next end carries that call's id.
type claudeBackground struct {
	backgroundTracker
	calls map[string]claudeBackgroundCall
	// agents holds the description of each subagent, by its id, and resumed
	// the call that last sent one on.
	agents, resumed map[string]string
	// wakeup is the id of the wake-up Claude has set, "" for none.
	wakeup string
}

type claudeBackgroundCall struct {
	name        string
	command     string
	description string
	timeoutMS   int64
	persistent  bool
}

var (
	claudeTaskIDPattern     = regexp.MustCompile(`<task-id>\s*([^<\s]+)\s*</task-id>`)
	claudeTaskCallPattern   = regexp.MustCompile(`<tool-use-id>\s*([^<\s]+)\s*</tool-use-id>`)
	claudeTaskStatusPattern = regexp.MustCompile(`<status>\s*([^<\s]+)\s*</status>`)

	claudeBackgroundMarkers = [][]byte{
		[]byte(`"tool_use"`),
		[]byte(`"toolUseResult"`),
		[]byte(`task-notification`),
	}
)

type claudeBackgroundRecord struct {
	Type          string          `json:"type"`
	Timestamp     string          `json:"timestamp"`
	IsSidechain   bool            `json:"isSidechain"`
	Message       json.RawMessage `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Attachment    *struct {
		Type   string          `json:"type"`
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
	Content json.RawMessage `json:"content"`
}

type claudeBackgroundInput struct {
	Command     string `json:"command"`
	Description string `json:"description"`
	TimeoutMS   int64  `json:"timeout_ms"`
	Persistent  bool   `json:"persistent"`
	TaskID      string `json:"task_id"`
	ShellID     string `json:"shell_id"`
	BashID      string `json:"bash_id"`
	// ID is the job CronDelete ends, Prompt and Reason say what a cron job
	// or a wake-up is for.
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	Reason string `json:"reason"`
}

type claudeBackgroundResult struct {
	BackgroundTaskID string `json:"backgroundTaskId"`
	TaskID           string `json:"taskId"`
	AgentID          string `json:"agentId"`
	IsAsync          bool   `json:"isAsync"`
	Status           string `json:"status"`
	TimeoutMS        int64  `json:"timeoutMs"`
	Persistent       *bool  `json:"persistent"`
	ResumedAgentID   string `json:"resumedAgentId"`
	// ID, HumanSchedule, Recurring, NextFireAt and MaxAgeMS are CronCreate's,
	// DelaySeconds and Stopped ScheduleWakeup's.
	ID            string `json:"id"`
	HumanSchedule string `json:"humanSchedule"`
	Recurring     bool   `json:"recurring"`
	NextFireAt    int64  `json:"nextFireAt"`
	MaxAgeMS      int64  `json:"maxAgeMs"`
	DelaySeconds  int64  `json:"clampedDelaySeconds"`
	Stopped       bool   `json:"stopped"`
}

// observe feeds one JSONL record to the tracker.
func (b *claudeBackground) observe(line []byte, fallback time.Time) {
	relevant := false
	for _, marker := range claudeBackgroundMarkers {
		if bytes.Contains(line, marker) {
			relevant = true
			break
		}
	}
	if !relevant {
		return
	}
	var rec claudeBackgroundRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return
	}
	// A subagent's own records describe its work, not the main agent's.
	if rec.IsSidechain {
		return
	}
	at := fallback
	if rec.Timestamp != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
			at = ts
		}
	}
	switch rec.Type {
	case "assistant":
		b.observeCalls(rec.Message)
	case "user":
		b.observeUser(rec, at)
	case "attachment":
		if rec.Attachment != nil && rec.Attachment.Type == "queued_command" {
			b.observeNotification(jsonString(rec.Attachment.Prompt))
		}
	case "queue-operation":
		b.observeNotification(jsonString(rec.Content))
	}
}

func (b *claudeBackground) observeCalls(raw json.RawMessage) {
	var msg struct {
		Content []struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}
	for _, block := range msg.Content {
		if block.Type != "tool_use" || block.ID == "" {
			continue
		}
		var in claudeBackgroundInput
		_ = json.Unmarshal(block.Input, &in)
		switch block.Name {
		case "Bash", "Monitor", "Agent", "Task", "SendMessage", "CronCreate", "ScheduleWakeup":
			description := strings.TrimSpace(in.Description)
			switch block.Name {
			case "CronCreate":
				description = strings.TrimSpace(in.Prompt)
			case "ScheduleWakeup":
				description = strings.TrimSpace(in.Reason)
			}
			if b.calls == nil || len(b.calls) >= maxTrackedCalls {
				b.calls = make(map[string]claudeBackgroundCall)
			}
			b.calls[block.ID] = claudeBackgroundCall{
				name:        block.Name,
				command:     strings.TrimSpace(in.Command),
				description: description,
				timeoutMS:   in.TimeoutMS,
				persistent:  in.Persistent,
			}
		case "TaskStop", "KillShell", "KillBash":
			for _, id := range []string{in.TaskID, in.ShellID, in.BashID} {
				b.end(id)
			}
		case "CronDelete":
			b.end(in.ID)
		}
	}
}

func (b *claudeBackground) observeUser(rec claudeBackgroundRecord, at time.Time) {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(rec.Message, &msg); err != nil {
		return
	}
	content := bytes.TrimSpace(msg.Content)
	if len(content) == 0 {
		return
	}
	if content[0] == '"' {
		b.observeNotification(jsonString(content))
		return
	}
	var blocks []struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		ToolUseID string `json:"tool_use_id"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return
	}
	for _, block := range blocks {
		switch block.Type {
		case "text":
			b.observeNotification(block.Text)
		case "tool_result":
			call, ok := b.calls[block.ToolUseID]
			if !ok {
				continue
			}
			delete(b.calls, block.ToolUseID)
			b.observeResult(block.ToolUseID, call, rec.ToolUseResult, at)
		}
	}
}

func (b *claudeBackground) observeResult(callID string, call claudeBackgroundCall, raw json.RawMessage, at time.Time) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var res claudeBackgroundResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return
	}
	if res.AgentID != "" && (call.name == "Agent" || call.name == "Task") {
		if b.agents == nil || len(b.agents) >= maxTrackedCalls {
			b.agents = make(map[string]string)
		}
		b.agents[res.AgentID] = call.description
	}
	switch {
	case call.name == "SendMessage":
		if res.ResumedAgentID == "" {
			return
		}
		if b.resumed == nil || len(b.resumed) >= maxTrackedCalls {
			b.resumed = make(map[string]string)
		}
		b.resumed[res.ResumedAgentID] = callID
		b.restart(model.BackgroundJob{
			ID: res.ResumedAgentID, Kind: model.BackgroundAgent,
			Description: b.agents[res.ResumedAgentID], StartedAt: at,
		})
	case call.name == "CronCreate":
		if res.ID == "" {
			return
		}
		description := call.description
		if res.HumanSchedule != "" {
			description = strings.TrimSuffix(res.HumanSchedule+": "+description, ": ")
		}
		var expires time.Time
		switch {
		case !res.Recurring && res.NextFireAt > 0:
			expires = time.UnixMilli(res.NextFireAt)
		case res.Recurring && res.MaxAgeMS > 0:
			expires = at.Add(time.Duration(res.MaxAgeMS) * time.Millisecond)
		}
		b.start(model.BackgroundJob{
			ID: res.ID, Kind: model.BackgroundMonitor, Description: description, StartedAt: at,
		}, expires)
	case call.name == "ScheduleWakeup":
		// Claude keeps one wake-up: a new one, or a stop, replaces it.
		b.end(b.wakeup)
		b.wakeup = ""
		if res.Stopped || res.DelaySeconds <= 0 {
			return
		}
		b.wakeup = callID
		b.start(model.BackgroundJob{
			ID: callID, Kind: model.BackgroundMonitor, Description: call.description, StartedAt: at,
		}, at.Add(time.Duration(res.DelaySeconds)*time.Second))
	case res.BackgroundTaskID != "":
		// A Bash call started in the background, or a foreground command
		// moved there.
		b.start(model.BackgroundJob{
			ID: res.BackgroundTaskID, Kind: model.BackgroundShell,
			Command: call.command, Description: call.description, StartedAt: at,
		}, time.Time{})
	case call.name == "Monitor" && res.TaskID != "":
		timeout := res.TimeoutMS
		if timeout <= 0 {
			timeout = call.timeoutMS
		}
		persistent := call.persistent
		if res.Persistent != nil {
			persistent = *res.Persistent
		}
		var expires time.Time
		if !persistent && timeout > 0 {
			expires = at.Add(time.Duration(timeout) * time.Millisecond)
		}
		b.start(model.BackgroundJob{
			ID: res.TaskID, Kind: model.BackgroundMonitor,
			Command: call.command, Description: call.description, StartedAt: at,
		}, expires)
	case res.AgentID != "" && (res.IsAsync || res.Status == "async_launched"):
		b.start(model.BackgroundJob{
			ID: res.AgentID, Kind: model.BackgroundAgent,
			Description: call.description, StartedAt: at,
		}, time.Time{})
	}
}

// observeNotification ends the jobs a <task-notification> reports finished.
// A notification without a status is a monitor event: the monitor runs on.
func (b *claudeBackground) observeNotification(text string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<task-notification>") {
		return
	}
	status := claudeTaskStatusPattern.FindStringSubmatch(text)
	if status == nil {
		return
	}
	ended := ""
	if m := claudeTaskCallPattern.FindStringSubmatch(text); m != nil {
		ended = m[1]
	}
	for _, m := range claudeTaskIDPattern.FindAllStringSubmatch(text, -1) {
		// Claude logs a notification again when the agent reads it. One of
		// an earlier end must not end a subagent sent on since.
		if by := b.resumed[m[1]]; by != "" && ended != "" && by != ended {
			continue
		}
		b.end(m[1])
	}
}

func (b *claudeBackground) resetAll() {
	b.reset()
	b.calls, b.agents, b.resumed, b.wakeup = nil, nil, nil, ""
}

// jsonString decodes a JSON string value, or returns "" for anything else.
func jsonString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}
