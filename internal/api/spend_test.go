package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSpendPolicyEndpoints(t *testing.T) {
	srv, _ := testServer(t)
	endpoint := srv.URL + "/api/spend-policy"
	var initial model.SpendStatus
	if code := doJSON(t, http.MethodGet, endpoint, nil, &initial); code != http.StatusOK ||
		initial.Revision != 1 || initial.DailyLimitCents != nil || initial.TaskLimitCents != nil ||
		initial.AlertPercent == nil || *initial.AlertPercent != 80 || initial.DayResetsAt.IsZero() {
		t.Fatalf("default policy = %d %+v", code, initial)
	}
	type update struct {
		model.SpendPolicy
		Revision int64 `json:"revision"`
	}
	daily, task, pct := int64(2000), int64(500), 75
	in := update{SpendPolicy: model.SpendPolicy{DailyLimitCents: &daily, TaskLimitCents: &task, AlertPercent: &pct}}
	if code := doJSON(t, http.MethodPut, endpoint, in, nil); code != http.StatusBadRequest {
		t.Fatalf("set policy without revision = %d", code)
	}
	in.Revision = initial.Revision
	zero := int64(0)
	for name, bad := range map[string]update{
		"zero task limit": {SpendPolicy: model.SpendPolicy{TaskLimitCents: &zero}, Revision: in.Revision},
		"warning at 100":  {SpendPolicy: model.SpendPolicy{AlertPercent: ptrTo(100)}, Revision: in.Revision},
		"negative limit":  {SpendPolicy: model.SpendPolicy{MonthlyLimitCents: ptrTo(int64(-1))}, Revision: in.Revision},
	} {
		if code := doJSON(t, http.MethodPut, endpoint, bad, nil); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}
	if code := doJSON(t, http.MethodPut, endpoint, in, nil); code != http.StatusNoContent {
		t.Fatalf("set policy = %d", code)
	}
	var saved model.SpendStatus
	if code := doJSON(t, http.MethodGet, endpoint, nil, &saved); code != http.StatusOK ||
		saved.Revision != 2 || saved.DailyLimitCents == nil || *saved.DailyLimitCents != daily ||
		saved.TaskLimitCents == nil || *saved.TaskLimitCents != task || *saved.AlertPercent != pct {
		t.Fatalf("saved policy = %d %+v", code, saved)
	}
	var refusal errBody
	if code := doJSON(t, http.MethodPut, endpoint, in, &refusal); code != http.StatusConflict ||
		refusal.Error.Code != "spend_policy_changed" {
		t.Fatalf("stale write = %d %+v", code, refusal)
	}
}

func ptrTo[T any](v T) *T { return &v }
