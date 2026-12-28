package api

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// metricsHealthTimeout bounds the herdr ping inside /api/metrics. A scrape must
// never hang on a wedged socket.
const metricsHealthTimeout = 2 * time.Second

// httpCounterKey caps label cardinality to the method bucket and numeric
// status code.
type httpCounterKey struct {
	method string
	status string
}

// httpCounters is the concurrency-safe request counter behind
// platform_http_requests_total.
type httpCounters struct {
	m sync.Map // httpCounterKey -> *atomic.Int64
}

func (c *httpCounters) observe(method string, status int) {
	key := httpCounterKey{method: methodBucket(method), status: strconv.Itoa(status)}
	v, ok := c.m.Load(key)
	if !ok {
		v, _ = c.m.LoadOrStore(key, new(atomic.Int64))
	}
	v.(*atomic.Int64).Add(1)
}

// methodBucket folds uncommon verbs into OTHER.
func methodBucket(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete:
		return method
	default:
		return "OTHER"
	}
}

type httpRequestCount struct {
	method string
	status string
	count  int64
}

func (c *httpCounters) snapshot() []httpRequestCount {
	out := make([]httpRequestCount, 0)
	c.m.Range(func(k, v any) bool {
		key := k.(httpCounterKey)
		out = append(out, httpRequestCount{method: key.method, status: key.status, count: v.(*atomic.Int64).Load()})
		return true
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].method != out[j].method {
			return out[i].method < out[j].method
		}
		return out[i].status < out[j].status
	})
	return out
}

// handleMetrics renders a small Prometheus text document. It is public (no
// auth) and contains no secrets: counts, uptime and health only.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	// One budget for the whole scrape: a busy database or a wedged herdr
	// socket must never hold the response open.
	ctx, cancel := context.WithTimeout(r.Context(), metricsHealthTimeout)
	defer cancel()

	statuses := []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	}
	counts := make(map[string]int, len(statuses))
	if got, err := s.orch.TaskCounts(ctx); err != nil {
		s.log.Warn("metrics: task counts", "err", err)
	} else {
		counts = got
	}
	activeRuns := 0
	if n, err := s.orch.ActiveRunCount(ctx); err != nil {
		s.log.Warn("metrics: active runs", "err", err)
	} else {
		activeRuns = n
	}
	herdrUp := 0
	if s.orch.HealthWithin(ctx, metricsHealthTimeout).OK {
		herdrUp = 1
	}

	var b strings.Builder
	writeMetricFamily(&b, "platform_up", "1 when the HTTP server is serving requests.", "gauge")
	writeMetricValue(&b, "platform_up", "", "1")

	writeMetricFamily(&b, "platform_uptime_seconds", "Seconds since the HTTP server started.", "gauge")
	writeMetricValue(&b, "platform_uptime_seconds", "",
		strconv.FormatFloat(time.Since(s.started).Seconds(), 'f', 3, 64))

	writeMetricFamily(&b, "platform_tasks", "Tasks by lifecycle status.", "gauge")
	for _, status := range statuses {
		writeMetricValue(&b, "platform_tasks",
			`{status="`+string(status)+`"}`,
			strconv.Itoa(counts[string(status)]))
	}

	writeMetricFamily(&b, "platform_active_runs", "Runs that have not ended.", "gauge")
	writeMetricValue(&b, "platform_active_runs", "", strconv.Itoa(activeRuns))

	writeMetricFamily(&b, "platform_sse_subscribers", "Currently connected SSE clients.", "gauge")
	writeMetricValue(&b, "platform_sse_subscribers", "", strconv.Itoa(s.orch.Bus().Subscribers()))

	writeMetricFamily(&b, "platform_dropped_events_total", "Events dropped for slow SSE subscribers.", "counter")
	writeMetricValue(&b, "platform_dropped_events_total", "", strconv.FormatUint(s.orch.Bus().Dropped(), 10))

	writeMetricFamily(&b, "platform_herdr_up", "1 when herdr answers a short health ping.", "gauge")
	writeMetricValue(&b, "platform_herdr_up", "", strconv.Itoa(herdrUp))

	globalPause, projectPauses := s.orch.PauseCounts()
	paused := "0"
	if globalPause {
		paused = "1"
	}
	writeMetricFamily(&b, "platform_paused", "1 while the whole instance is paused: no new agent work starts.", "gauge")
	writeMetricValue(&b, "platform_paused", "", paused)
	writeMetricFamily(&b, "platform_paused_projects", "Projects paused on their own.", "gauge")
	writeMetricValue(&b, "platform_paused_projects", "", strconv.Itoa(projectPauses))

	writeMetricFamily(&b, "platform_http_requests_total", "HTTP requests served, by method and status.", "counter")
	for _, c := range s.counters.snapshot() {
		writeMetricValue(&b, "platform_http_requests_total",
			`{method="`+c.method+`",status="`+c.status+`"}`,
			strconv.FormatInt(c.count, 10))
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func writeMetricFamily(b *strings.Builder, name, help, typ string) {
	b.WriteString("# HELP ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(help)
	b.WriteByte('\n')
	b.WriteString("# TYPE ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(typ)
	b.WriteByte('\n')
}

func writeMetricValue(b *strings.Builder, name, labels, value string) {
	b.WriteString(name)
	b.WriteString(labels)
	b.WriteByte(' ')
	b.WriteString(value)
	b.WriteByte('\n')
}
