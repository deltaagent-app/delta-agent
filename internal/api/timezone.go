package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// timezoneHeader carries the IANA zone of the browser a request came from.
// The SPA sends it with every request.
const timezoneHeader = "X-Platform-Timezone"

// personZone is the zone Agent Work sources ranges and Insights weeks are
// cut in for the caller: a signed-in person's own choice, else the zone
// their browser sends, else "" and each feature keeps its own default (a
// selection's saved zone, the server's zone). A header naming no zone this
// host knows counts as absent.
func personZone(r *http.Request) string {
	if c := callerOf(r); c.user != nil && c.user.Timezone != "" {
		return c.user.Timezone
	}
	zone, err := orchestrator.NormalizeTimeZone(r.Header.Get(timezoneHeader))
	if err != nil {
		return ""
	}
	return zone
}
