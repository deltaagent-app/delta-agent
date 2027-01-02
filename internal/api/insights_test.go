package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestCrossProjectInsightsEndpoint(t *testing.T) {
	srv, _ := testServer(t)
	url := srv.URL + "/api/projects/insights"

	var raw map[string]json.RawMessage
	if code := doJSON(t, "GET", url, nil, &raw); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	// An empty server answers with empty lists, never null.
	if string(raw["projects"]) != "[]" {
		t.Errorf("projects = %s, want []", raw["projects"])
	}
	// Without unfiled runs there is no unfiled row to draw.
	if unfiled, ok := raw["unfiled"]; ok {
		t.Errorf("unfiled = %s, want it absent", unfiled)
	}

	cases := []struct {
		query string
		weeks int
	}{
		{"", model.InsightsDefaultWeeks},
		{"?weeks=3", 3},
		{"?weeks=99", model.InsightsMaxWeeks},
		{"?weeks=0", 1},
		{"?weeks=soon", model.InsightsDefaultWeeks},
	}
	for _, tc := range cases {
		var got model.CrossProjectInsights
		if code := doJSON(t, "GET", url+tc.query, nil, &got); code != http.StatusOK {
			t.Fatalf("%q: status = %d", tc.query, code)
		}
		if len(got.Weeks) != tc.weeks || len(got.Weekly) != tc.weeks {
			t.Errorf("%q: weeks = %d/%d, want %d", tc.query, len(got.Weeks), len(got.Weekly), tc.weeks)
		}
		if got.Timezone == "" {
			t.Errorf("%q: timezone is empty", tc.query)
		}
	}
}

func TestProjectInsightsEndpoint(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/api/projects/" + project.ID + "/insights"

	var raw map[string]json.RawMessage
	if code := doJSON(t, "GET", url, nil, &raw); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	// A new project answers with empty lists, never null.
	for _, key := range []string{"agents", "schedules"} {
		if string(raw[key]) != "[]" {
			t.Errorf("%s = %s, want []", key, raw[key])
		}
	}

	cases := []struct {
		query string
		weeks int
	}{
		{"", model.InsightsDefaultWeeks},
		{"?weeks=3", 3},
		{"?weeks=99", model.InsightsMaxWeeks},
		{"?weeks=0", 1},
		{"?weeks=soon", model.InsightsDefaultWeeks},
	}
	for _, tc := range cases {
		var got model.ProjectInsights
		if code := doJSON(t, "GET", url+tc.query, nil, &got); code != http.StatusOK {
			t.Fatalf("%q: status = %d", tc.query, code)
		}
		if len(got.Weeks) != tc.weeks || len(got.Cost.Weeks) != tc.weeks ||
			len(got.Waits.Weeks) != tc.weeks || len(got.Outcomes.Weeks) != tc.weeks {
			t.Errorf("%q: weeks = %d/%d/%d/%d, want %d", tc.query, len(got.Weeks),
				len(got.Cost.Weeks), len(got.Waits.Weeks), len(got.Outcomes.Weeks), tc.weeks)
		}
		if got.ProjectID != project.ID || got.Timezone == "" {
			t.Errorf("%q: project %q timezone %q", tc.query, got.ProjectID, got.Timezone)
		}
	}

	if code := doJSON(t, "GET", srv.URL+"/api/projects/prj_missing/insights", nil, nil); code != http.StatusNotFound {
		t.Errorf("unknown project status = %d, want 404", code)
	}
}
