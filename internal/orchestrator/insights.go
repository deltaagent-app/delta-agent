package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// insightsZone is where Insights cuts its weeks: the person's zone (their
// account's, else their browser's, as the API resolved it), else the
// server's. A zone this host no longer knows falls back to the server's.
func insightsZone(zone string) (*time.Location, string) {
	if zone != "" {
		if loc, err := loadScheduleZone(zone); err == nil {
			return loc, loc.String()
		}
	}
	return time.Local, serverZoneName()
}

// ProjectInsights returns the project's aggregated history over the given
// number of local calendar weeks (clamped to 1–26), cut in zone (an IANA
// name; "" is the server's zone).
func (o *Orchestrator) ProjectInsights(ctx context.Context, projectID string, weeks int, zone string) (*model.ProjectInsights, error) {
	if _, err := o.getProject(ctx, projectID); err != nil {
		return nil, err
	}
	weeks = min(max(weeks, 1), model.InsightsMaxWeeks)
	loc, name := insightsZone(zone)
	out, err := o.st.ProjectInsights(ctx, projectID, weeks, time.Now(), loc)
	if err != nil {
		return nil, err
	}
	out.TimezoneName = name
	return out, nil
}

// CrossProjectInsights returns spend across every project over the given
// number of local calendar weeks (clamped to 1–26), cut in zone (an IANA
// name; "" is the server's zone).
func (o *Orchestrator) CrossProjectInsights(ctx context.Context, weeks int, zone string) (*model.CrossProjectInsights, error) {
	weeks = min(max(weeks, 1), model.InsightsMaxWeeks)
	loc, name := insightsZone(zone)
	out, err := o.st.CrossProjectInsights(ctx, weeks, time.Now(), loc)
	if err != nil {
		return nil, err
	}
	out.TimezoneName = name
	return out, nil
}
