// Package modelstub is a local stand-in for the model APIs that the agent CLIs
// call, for tests that start a real CLI without an account. It speaks
// Anthropic's Messages, OpenAI's Responses and Gemini's generateContent,
// streamed, and plays a fixed script: each turn the CLI hands back what its
// last tool call gave, and gets the next step.
//
// Nothing but tests uses it. stdlib only.
package modelstub

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Step is one answer of the model: a call of the first of Tools the CLI offers,
// or Text, which ends the turn.
type Step struct {
	// Tools are the names of one tool across CLIs and versions, in order.
	Tools []string
	// Input is the call's input, by tool name and the results so far. A tool
	// that takes text instead of fields (Codex's exec) gets the value of
	// "input".
	Input func(tool string, results []string) map[string]any
	Text  string
}

// Request is one request a CLI made for an answer.
type Request struct {
	Path string
	// Tools are the tools it offers the model, by name; one the provider runs
	// itself is there under its type.
	Tools []string
	// Hosted are those of Tools that the provider runs.
	Hosted []string
	// Results is what the calls since the person's last message gave, oldest
	// first.
	Results []string
	Body    json.RawMessage

	// calls are how a tool is called where that is not by its name alone.
	calls map[string]object
}

// Server plays Steps to every conversation that offers tools.
type Server struct {
	// Steps are played in order; after the last the answer is "done".
	Steps []Step
	// Log, when set, gets every request.
	Log func(Request)

	mu       sync.Mutex
	requests []Request
	id       int
}

// Requests are the requests that offered tools, oldest first.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Results is the longest list of results a request carried: what every call of
// the script gave.
func (s *Server) Results() []string {
	var out []string
	for _, r := range s.Requests() {
		if len(r.Results) >= len(out) {
			out = r.Results
		}
	}
	return out
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	body, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/messages"):
		s.answer(w, path, body, readAnthropic, writeAnthropic)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/responses"):
		s.answer(w, path, body, readOpenAI, writeOpenAI)
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":streamGenerateContent"):
		s.answer(w, path, body, readGemini, writeGemini)
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":generateContent"):
		w.Header().Set("Content-Type", "application/json")
		s.answer(w, path, body, readGemini, writeGeminiWhole)
	case strings.HasSuffix(path, "/models"):
		writeJSON(w, map[string]any{"object": "list", "data": []any{}, "models": []any{}})
	default:
		if s.Log != nil {
			s.Log(Request{Path: r.Method + " " + path, Body: body})
		}
		http.NotFound(w, r)
	}
}

func (s *Server) answer(w http.ResponseWriter, path string, body []byte,
	read func([]byte) Request, write func(io.Writer, int, Request, string, map[string]any, string)) {
	req := read(body)
	req.Path, req.Body = path, body
	if s.Log != nil {
		s.Log(req)
	}
	s.mu.Lock()
	s.id++
	id := s.id
	if len(req.Tools) > 0 {
		s.requests = append(s.requests, req)
	}
	s.mu.Unlock()
	tool, input, text := "", map[string]any(nil), "done"
	if n := len(req.Results); len(req.Tools) > 0 && n < len(s.Steps) {
		step := s.Steps[n]
		text = step.Text
		for _, name := range step.Tools {
			if slices.Contains(req.Tools, name) {
				tool, input = name, step.Input(name, req.Results)
				break
			}
		}
		if tool == "" && text == "" {
			text = fmt.Sprintf("no tool of %v", step.Tools)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	write(w, id, req, tool, input, text)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func event(w io.Writer, name string, v any) {
	raw, _ := json.Marshal(v)
	if name != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", name)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
}

type object = map[string]any

// text is the text in v, whatever it is nested in.
func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, e := range v {
			b.WriteString(text(e))
		}
		return b.String()
	case object:
		for _, k := range []string{"text", "output", "content", "error"} {
			if t, ok := v[k]; ok {
				return text(t)
			}
		}
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	return ""
}

// Anthropic Messages.

func readAnthropic(body []byte) Request {
	var in struct {
		Tools []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"tools"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &in)
	var req Request
	for _, t := range in.Tools {
		if t.Type != "" && t.Type != "custom" {
			req.Hosted = append(req.Hosted, t.Type)
		}
		req.Tools = append(req.Tools, t.Name)
	}
	for _, m := range in.Messages {
		blocks, _ := m.Content.([]any)
		for _, b := range blocks {
			if o, _ := b.(object); o["type"] == "tool_result" {
				req.Results = append(req.Results, text(o["content"]))
			}
		}
	}
	return req
}

func writeAnthropic(w io.Writer, id int, _ Request, tool string, input map[string]any, text string) {
	event(w, "message_start", object{"type": "message_start", "message": object{
		"id": fmt.Sprintf("msg_%d", id), "type": "message", "role": "assistant", "model": "claude-stand-in", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": object{"input_tokens": 10, "output_tokens": 1}}})
	stop := "end_turn"
	if tool != "" {
		stop = "tool_use"
		raw, _ := json.Marshal(input)
		event(w, "content_block_start", object{"type": "content_block_start", "index": 0,
			"content_block": object{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", id), "name": tool, "input": object{}}})
		event(w, "content_block_delta", object{"type": "content_block_delta", "index": 0,
			"delta": object{"type": "input_json_delta", "partial_json": string(raw)}})
	} else {
		event(w, "content_block_start", object{"type": "content_block_start", "index": 0, "content_block": object{"type": "text", "text": ""}})
		event(w, "content_block_delta", object{"type": "content_block_delta", "index": 0, "delta": object{"type": "text_delta", "text": text}})
	}
	event(w, "content_block_stop", object{"type": "content_block_stop", "index": 0})
	event(w, "message_delta", object{"type": "message_delta", "delta": object{"stop_reason": stop, "stop_sequence": nil},
		"usage": object{"output_tokens": 10}})
	event(w, "message_stop", object{"type": "message_stop"})
}

// OpenAI Responses.

func readOpenAI(body []byte) Request {
	var in struct {
		Tools []object `json:"tools"`
		Input any      `json:"input"`
	}
	_ = json.Unmarshal(body, &in)
	items, _ := in.Input.([]any)
	for _, e := range items {
		// Newer models get their tools in the conversation.
		if o, _ := e.(object); o["type"] == "additional_tools" {
			more, _ := o["tools"].([]any)
			for _, t := range more {
				if t, _ := t.(object); t != nil {
					in.Tools = append(in.Tools, t)
				}
			}
		}
	}
	req := Request{calls: map[string]object{}}
	add := func(t object, namespace string) {
		kind, _ := t["type"].(string)
		name, _ := t["name"].(string)
		how := object{"type": "function_call", "name": name}
		switch kind {
		case "function":
		case "custom":
			how["type"] = "custom_tool_call"
		default:
			req.Tools, req.Hosted = append(req.Tools, kind), append(req.Hosted, kind)
			return
		}
		if namespace != "" {
			how["namespace"] = namespace
		}
		req.Tools, req.calls[name] = append(req.Tools, name), how
	}
	for _, t := range in.Tools {
		if t["type"] != "namespace" {
			add(t, "")
			continue
		}
		name, _ := t["name"].(string)
		inner, _ := t["tools"].([]any)
		for _, e := range inner {
			if o, _ := e.(object); o != nil {
				add(o, name)
			}
		}
	}
	for _, e := range items {
		if o, _ := e.(object); o["type"] == "function_call_output" || o["type"] == "custom_tool_call_output" {
			req.Results = append(req.Results, text(o["output"]))
		}
	}
	return req
}

func writeOpenAI(w io.Writer, id int, req Request, tool string, input map[string]any, text string) {
	rid := fmt.Sprintf("resp_%d", id)
	item := object{"type": "message", "role": "assistant", "id": fmt.Sprintf("item_%d", id), "status": "completed",
		"content": []any{object{"type": "output_text", "text": text, "annotations": []any{}}}}
	if tool != "" {
		item = maps.Clone(req.calls[tool])
		item["id"], item["call_id"], item["status"] = fmt.Sprintf("item_%d", id), fmt.Sprintf("call_%d", id), "completed"
		if item["type"] == "custom_tool_call" {
			item["input"] = input["input"]
		} else {
			raw, _ := json.Marshal(input)
			item["arguments"] = string(raw)
		}
	}
	event(w, "response.created", object{"type": "response.created", "sequence_number": 0,
		"response": object{"id": rid, "object": "response", "created_at": 1, "model": "gpt-stand-in", "status": "in_progress", "output": []any{}}})
	event(w, "response.output_item.added", object{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": item})
	if tool == "" {
		event(w, "response.output_text.delta", object{"type": "response.output_text.delta", "sequence_number": 2,
			"item_id": item["id"], "output_index": 0, "content_index": 0, "delta": text})
	}
	event(w, "response.output_item.done", object{"type": "response.output_item.done", "sequence_number": 3, "output_index": 0, "item": item})
	event(w, "response.completed", object{"type": "response.completed", "sequence_number": 4,
		"response": object{"id": rid, "object": "response", "created_at": 1, "model": "gpt-stand-in", "status": "completed", "output": []any{item},
			"usage": object{"input_tokens": 10, "output_tokens": 10, "total_tokens": 20,
				"input_tokens_details": object{"cached_tokens": 0}, "output_tokens_details": object{"reasoning_tokens": 0}}}})
}

// Gemini generateContent.

func readGemini(body []byte) Request {
	var in struct {
		Tools    []object `json:"tools"`
		Contents []struct {
			Parts []object `json:"parts"`
		} `json:"contents"`
	}
	_ = json.Unmarshal(body, &in)
	var req Request
	for _, t := range in.Tools {
		for kind, v := range t {
			list, ok := v.([]any)
			if !ok || kind != "functionDeclarations" && kind != "function_declarations" {
				req.Tools, req.Hosted = append(req.Tools, kind), append(req.Hosted, kind)
				continue
			}
			for _, e := range list {
				if o, _ := e.(object); o != nil {
					n, _ := o["name"].(string)
					req.Tools = append(req.Tools, n)
				}
			}
		}
	}
	for _, c := range in.Contents {
		for _, p := range c.Parts {
			if o, ok := p["functionResponse"].(object); ok {
				req.Results = append(req.Results, text(o["response"]))
			}
		}
	}
	return req
}

func geminiAnswer(id int, tool string, input map[string]any, text string) object {
	part := object{"text": text}
	if tool != "" {
		part = object{"functionCall": object{"id": fmt.Sprintf("call_%d", id), "name": tool, "args": input}, "thoughtSignature": "c3RhbmQtaW4="}
	}
	return object{
		"candidates":    []any{object{"index": 0, "finishReason": "STOP", "content": object{"role": "model", "parts": []any{part}}}},
		"usageMetadata": object{"promptTokenCount": 10, "candidatesTokenCount": 10, "totalTokenCount": 20},
		"modelVersion":  "gemini-stand-in", "responseId": fmt.Sprintf("resp_%d", id)}
}

func writeGemini(w io.Writer, id int, _ Request, tool string, input map[string]any, text string) {
	event(w, "", geminiAnswer(id, tool, input, text))
}

// writeGeminiWhole answers a call that is not streamed.
func writeGeminiWhole(w io.Writer, id int, _ Request, tool string, input map[string]any, text string) {
	_ = json.NewEncoder(w).Encode(geminiAnswer(id, tool, input, text))
}
