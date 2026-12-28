package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	openCodeServiceFile = "service.json"
	openCodeUsagePath   = "/api/experimental/usage/limits"
	maxOpenCodeBody     = 1 << 20
)

// openCodeService is the discovery record the OpenCode background service
// writes for its clients. The password is used as basic-auth credentials on
// loopback, exactly as `opencode api` does.
type openCodeService struct {
	URL      string `json:"url"`
	Password string `json:"password"`
}

type openCodeLimitsResponse struct {
	Data *struct {
		Go *struct {
			Rolling openCodeMeter `json:"rolling"`
			Weekly  openCodeMeter `json:"weekly"`
			Monthly openCodeMeter `json:"monthly"`
		} `json:"go"`
	} `json:"data"`
}

type openCodeMeter struct {
	Percent  float64 `json:"percent"`
	Limited  bool    `json:"limited"`
	ResetsAt int64   `json:"resetsAt"`
}

// openCode reads the Go plan allowance from the local OpenCode server. The
// console has no public quota API, so the server's own usage endpoint is the
// only read-only source.
func (c *Collector) openCode(ctx context.Context) Provider {
	const kind, label = KindOpenCode, "OpenCode Go"

	svc, err := readOpenCodeService(c.openCodeStateDir)
	if err != nil {
		return unavailable(kind, label, err.Error())
	}

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	url := strings.TrimRight(svc.URL, "/") + openCodeUsagePath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return unavailable(kind, label, "OpenCode usage could not be requested.")
	}
	req.SetBasicAuth("opencode", svc.Password)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return unavailable(kind, label, "OpenCode usage check was cancelled.")
		}
		return unavailable(kind, label, "OpenCode's background service is not reachable.")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenCodeBody))
	if err != nil {
		return unavailable(kind, label, "OpenCode usage response could not be read.")
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return unavailable(kind, label, "OpenCode's service credentials were rejected.")
	case http.StatusNotFound:
		return unavailable(kind, label, "This OpenCode version has no usage endpoint; update OpenCode.")
	default:
		return unavailable(kind, label, fmt.Sprintf("OpenCode usage request failed (HTTP %d).", resp.StatusCode))
	}

	var usage openCodeLimitsResponse
	if err := json.Unmarshal(body, &usage); err != nil {
		return unavailable(kind, label, "OpenCode usage response was not understood.")
	}
	if usage.Data == nil {
		return unavailable(kind, label, "OpenCode Console is not signed in.")
	}
	if usage.Data.Go == nil {
		return unavailable(kind, label, "This OpenCode workspace has no Go plan.")
	}

	at := c.now().UTC()
	windows := make([]Window, 0, 3)
	add := func(key, windowLabel string, meter openCodeMeter) {
		windows = append(windows, Window{
			Key:      key,
			Label:    windowLabel,
			Percent:  percent(meter.Percent),
			Limited:  meter.Limited || meter.Percent >= 100,
			ResetsAt: secondsTime(meter.ResetsAt),
		})
	}
	add("session", "5-hour", usage.Data.Go.Rolling)
	add("weekly", "Weekly", usage.Data.Go.Weekly)
	add("monthly", "Monthly", usage.Data.Go.Monthly)

	return Provider{
		Kind:      kind,
		Label:     label,
		Status:    StatusOK,
		Windows:   windows,
		UpdatedAt: &at,
	}
}

// readOpenCodeService reads the background service discovery file.
func readOpenCodeService(dir string) (openCodeService, error) {
	var svc openCodeService
	path := filepath.Join(dir, openCodeServiceFile)
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return svc, fmt.Errorf("OpenCode's background service is not running")
		}
		return svc, fmt.Errorf("OpenCode's service state could not be read")
	}
	if err := json.Unmarshal(body, &svc); err != nil {
		return svc, fmt.Errorf("OpenCode's service state could not be read")
	}
	if strings.TrimSpace(svc.URL) == "" || strings.TrimSpace(svc.Password) == "" {
		return svc, fmt.Errorf("OpenCode's background service is not ready")
	}
	return svc, nil
}
