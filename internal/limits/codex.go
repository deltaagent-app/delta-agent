package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// codexTailBytes bounds the backwards scan for the newest rate-limit
	// event. A rollout can be large, but the last token_count is normally
	// within a few hundred kilobytes of the end.
	codexTailBytes = 8 << 20
	// codexMaxFiles bounds how many recent rollouts are inspected when the
	// newest one has no rate-limit event yet.
	codexMaxFiles = 6
)

type codexRecord struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexEventPayload struct {
	RateLimits *codexRateLimits `json:"rate_limits"`
}

// codexRateLimits mirrors the rate_limits object Codex writes on token_count
// events (and any later event that carries the same object).
type codexRateLimits struct {
	Primary   *codexRateWindow `json:"primary"`
	Secondary *codexRateWindow `json:"secondary"`
	PlanType  string           `json:"plan_type"`
}

type codexRateWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

// codexTranscript retains the last known usage when a live read fails.
func (c *Collector) codexTranscript(ctx context.Context) Provider {
	const kind, label = KindCodex, "Codex"

	files, err := codexRollouts(c.codexHome)
	if err != nil || len(files) == 0 {
		return unavailable(kind, label, "No Codex session found; start a Codex turn to report its limits.")
	}

	tried := 0
	for _, path := range files {
		if tried >= codexMaxFiles || ctx.Err() != nil {
			break
		}
		tried++
		rateLimits, at, err := lastCodexRateLimits(path)
		if err != nil || rateLimits == nil {
			continue
		}
		windows := codexWindows(rateLimits)
		if len(windows) == 0 {
			if strings.TrimSpace(rateLimits.PlanType) == "" {
				return unavailable(kind, label, "Codex is using an API key; plan limits are only reported for a ChatGPT plan.")
			}
			return Provider{
				Kind:    kind,
				Label:   label,
				Plan:    displayPlan(rateLimits.PlanType),
				Status:  StatusOK,
				Windows: []Window{},
			}
		}
		provider := Provider{
			Kind:    kind,
			Label:   label,
			Plan:    displayPlan(rateLimits.PlanType),
			Status:  StatusOK,
			Windows: windows,
		}
		if !at.IsZero() {
			updated := at.UTC()
			provider.UpdatedAt = &updated
		}
		return provider
	}
	return unavailable(kind, label, "Codex has not reported a rate limit yet; start a Codex turn.")
}

// codexRollouts returns the newest rollout files first. The date tree and the
// timestamped file names both sort chronologically, so reverse lexical order
// visits the most recent session before older ones.
func codexRollouts(home string) ([]string, error) {
	root := filepath.Join(home, "sessions")
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable date folder must not hide the rest of the tree.
			return nil
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	return files, nil
}

// lastCodexRateLimits scans the tail of one rollout backwards for the newest
// event carrying rate limits. It returns the event timestamp so the UI can say
// how fresh the figure is.
func lastCodexRateLimits(path string) (*codexRateLimits, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	size := info.Size()
	start := size - codexTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, time.Time{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, codexTailBytes))
	if err != nil {
		return nil, time.Time{}, err
	}
	if start > 0 {
		// Drop the partial first line so a malformed slice cannot hide the
		// real events after it.
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			return nil, time.Time{}, nil
		}
		data = data[newline+1:]
	}

	lines := bytes.Split(data, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var rec codexRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.Type != "event_msg" {
			continue
		}
		var payload codexEventPayload
		if err := json.Unmarshal(rec.Payload, &payload); err != nil {
			continue
		}
		if payload.RateLimits == nil {
			continue
		}
		at := time.Time{}
		if rec.Timestamp != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
				at = parsed
			}
		}
		return payload.RateLimits, at, nil
	}
	return nil, time.Time{}, nil
}

// codexWindows labels the primary and secondary windows by their length.
func codexWindows(limits *codexRateLimits) []Window {
	out := make([]Window, 0, 2)
	add := func(key, fallback string, window *codexRateWindow) {
		if window == nil {
			return
		}
		switch window.WindowMinutes {
		case 300:
			key = "session"
		case 10080:
			key = "weekly"
		case 43200:
			key = "monthly"
		}
		// Some plans place a weekly window in the primary slot. Keep keys
		// unique if a window with an unspecified duration uses its slot key.
		for _, existing := range out {
			if existing.Key == key {
				key += "-secondary"
				break
			}
		}
		out = append(out, Window{
			Key:      key,
			Label:    codexWindowLabel(window.WindowMinutes, fallback),
			Percent:  percent(window.UsedPercent),
			Limited:  window.UsedPercent >= 100,
			ResetsAt: secondsTime(window.ResetsAt),
		})
	}
	add("session", "5-hour", limits.Primary)
	add("weekly", "Weekly", limits.Secondary)
	return out
}

// codexWindowLabel turns a window length into the name Codex users know.
func codexWindowLabel(minutes int, fallback string) string {
	switch {
	case minutes == 300:
		return "5-hour"
	case minutes == 10080:
		return "Weekly"
	case minutes == 60:
		return "Hourly"
	case minutes > 0 && minutes%1440 == 0:
		return fmt.Sprintf("%d-day", minutes/1440)
	case minutes > 0 && minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	default:
		return fallback
	}
}
