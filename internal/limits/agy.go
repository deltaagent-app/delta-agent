package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxAgyUsageBytes = 1 << 20

// Antigravity CLI's quota has two model groups. Gemini models draw on its
// Gemini windows and Claude and GPT models on its third-party windows; the
// bucket ids (gemini-weekly, gemini-5h, 3p-weekly, 3p-5h) carry the group.
const (
	agyGroupGemini     = "gemini"
	agyGroupThirdParty = "3p"
)

// agyUsageResponse is the JSON `agy usage --json` prints. The human-readable
// response text repeats the buckets with blank reset times for the Claude and
// GPT windows, so only the structured command data is read.
type agyUsageResponse struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Groups []agyUsageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type agyUsageGroup struct {
	Name    string           `json:"name"`
	Buckets []agyUsageBucket `json:"buckets"`
}

type agyUsageBucket struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

// agy reads the plan usage from Antigravity CLI. Its quota has two groups of
// models, each with a weekly and a 5-hour window.
func (c *Collector) agy(ctx context.Context) Provider {
	const kind, label = KindAgy, "Antigravity CLI"

	runCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	cmd := c.agyCommand(runCtx)
	var stdout, stderr limitedBuffer
	stdout.limit, stderr.limit = maxAgyUsageBytes, maxAgyUsageBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		// A failing invocation can still print a structured answer (for
		// example, a non-SUCCESS status with a response message).
		if provider, reason := parseAgyUsage(stdout.Bytes(), c.now().UTC()); provider.Status == StatusOK {
			provider.DefaultModel = c.agyDefaultModel()
			return provider
		} else if reason != "" && len(bytes.TrimSpace(stdout.Bytes())) > 0 && json.Valid(bytes.TrimSpace(stdout.Bytes())) {
			return unavailable(kind, label, reason)
		}
		if ctx.Err() != nil || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return unavailable(kind, label, "Antigravity CLI's usage check timed out.")
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
				return unavailable(kind, label, "Antigravity CLI is not installed.")
			}
			return unavailable(kind, label, "Antigravity CLI's usage could not be requested.")
		}
		text := strings.ToLower(stdout.String() + "\n" + stderr.String())
		if strings.Contains(text, "sign in") || strings.Contains(text, "signed out") ||
			strings.Contains(text, "not logged in") || strings.Contains(text, "login") {
			return unavailable(kind, label, "Antigravity CLI is not signed in. Run `agy login` to sign in.")
		}
		return unavailable(kind, label, "Antigravity CLI did not report usage.")
	}
	provider, reason := parseAgyUsage(stdout.Bytes(), c.now().UTC())
	if provider.Status == StatusOK {
		provider.DefaultModel = c.agyDefaultModel()
		return provider
	}
	if reason == "" {
		reason = "Antigravity CLI's usage response was not understood."
	}
	return unavailable(kind, label, reason)
}

// parseAgyUsage turns `agy usage --json` into the provider report. A non-empty
// reason explains why the report is unavailable.
func parseAgyUsage(raw []byte, at time.Time) (Provider, string) {
	const kind, label = KindAgy, "Antigravity CLI"

	var usage agyUsageResponse
	if err := json.Unmarshal(bytes.TrimSpace(raw), &usage); err != nil {
		return Provider{}, "Antigravity CLI's usage response was not understood."
	}
	if status := strings.TrimSpace(usage.Status); status != "" && !strings.EqualFold(status, "SUCCESS") {
		if response := strings.TrimSpace(usage.Response); response != "" {
			return Provider{}, "Antigravity CLI reported: " + response
		}
		return Provider{}, "Antigravity CLI did not report usage."
	}
	if usage.Command == nil || usage.Command.Data == nil || len(usage.Command.Data.Groups) == 0 {
		return Provider{}, "Antigravity CLI reported no usage limits."
	}

	windows := make([]Window, 0, 4)
	for _, group := range usage.Command.Data.Groups {
		groupName := strings.TrimSpace(group.Name)
		for _, bucket := range group.Buckets {
			if bucket.RemainingFraction == nil {
				continue
			}
			fraction := *bucket.RemainingFraction
			used := percent(100 * (1 - fraction))
			windowName := agyWindowName(bucket)
			key := strings.TrimSpace(bucket.ID)
			if key == "" {
				key = strings.ToLower(strings.Join(strings.Fields(groupName), "-")) + "-" + strings.ToLower(strings.TrimSpace(bucket.Window))
			}
			labelParts := []string{}
			if groupName != "" {
				labelParts = append(labelParts, groupName)
			}
			if windowName != "" {
				labelParts = append(labelParts, windowName)
			}
			windowLabel := strings.Join(labelParts, " · ")
			if windowLabel == "" {
				windowLabel = key
			}
			windows = append(windows, Window{
				Key:      key,
				Label:    windowLabel,
				Percent:  used,
				Limited:  fraction <= 0 || used >= 100,
				ResetsAt: agyResetTime(bucket.ResetTime),
			})
		}
	}
	if len(windows) == 0 {
		return Provider{}, "Antigravity CLI reported no usage limits."
	}
	provider := Provider{
		Kind:      kind,
		Label:     label,
		Status:    StatusOK,
		Windows:   windows,
		UpdatedAt: &at,
	}
	return provider, ""
}

// agyDefaultModel reads Antigravity CLI's configured default model from
// settings.json, or "" when the file has no model.
func (c *Collector) agyDefaultModel() string {
	raw, err := os.ReadFile(filepath.Join(c.home, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		return ""
	}
	var settings struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return ""
	}
	return strings.TrimSpace(settings.Model)
}

// AgyModelGroup reports which quota group of Antigravity CLI a model id or
// label draws on: "gemini" for Gemini models (including the Orchestrator
// models) and "3p" for Claude and GPT models. It returns "" for an empty or
// unrecognised model.
func AgyModelGroup(modelID string) string {
	id := strings.ToLower(strings.TrimSpace(modelID))
	switch {
	case id == "":
		return ""
	case strings.HasPrefix(id, agyGroupGemini), strings.HasPrefix(id, "orchestrator"):
		return agyGroupGemini
	case strings.HasPrefix(id, "claude"), strings.HasPrefix(id, "gpt"):
		return agyGroupThirdParty
	}
	return ""
}

// agyWindowName names a bucket's window the way the dashboard labels the
// other providers: Weekly and 5-hour.
func agyWindowName(bucket agyUsageBucket) string {
	switch strings.ToLower(strings.TrimSpace(bucket.Window)) {
	case "weekly":
		return "Weekly"
	case "5h", "5-hour", "5_hour", "five_hour", "five-hour":
		return "5-hour"
	}
	name := strings.ToLower(bucket.Name + " " + bucket.ID)
	switch {
	case strings.Contains(name, "week"):
		return "Weekly"
	case strings.Contains(name, "5h") || strings.Contains(name, "5-hour") ||
		strings.Contains(name, "5 hour") || strings.Contains(name, "five hour"):
		return "5-hour"
	}
	if window := strings.TrimSpace(bucket.Window); window != "" {
		return displayPlan(window)
	}
	return "Limit"
}

// agyResetTime parses an RFC3339 reset timestamp; an absent or malformed one
// leaves the reset unknown.
func agyResetTime(value string) *time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil
	}
	at = at.UTC()
	return &at
}

// limitedBuffer keeps the first limit bytes written and discards the rest, so
// a misbehaving CLI cannot grow memory without bound.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 {
		if remaining := b.limit - b.buf.Len(); remaining > 0 {
			if len(p) > remaining {
				b.buf.Write(p[:remaining])
			} else {
				b.buf.Write(p)
			}
		}
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }
