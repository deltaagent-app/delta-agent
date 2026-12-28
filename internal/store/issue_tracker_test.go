package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestJiraTrackerReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "project.db")
	writeTestStore(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	tracker := model.IssueTracker{ProjectID: "prj_demo", Provider: "jira", Repo: "ENG", BaseURL: "https://demo.atlassian.net", TokenSecret: "JIRA_SYNC", Enabled: true, Import: true, ImportStatus: model.IssueBacklog}
	if _, err := s.PutIssueTracker(ctx, tracker); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordIssueTrackerSync(ctx, tracker.ProjectID, &testBase, testBase, ""); err != nil {
		t.Fatal(err)
	}
	comment := testBase.Add(time.Millisecond)
	if err := s.RecordIssueCommentCursor(ctx, tracker.ProjectID, comment); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetIssueTracker(ctx, tracker.ProjectID)
	if err != nil || got.Provider != tracker.Provider || got.Repo != tracker.Repo || got.BaseURL != tracker.BaseURL || got.TokenSecret != tracker.TokenSecret || got.Cursor == nil || !got.Cursor.Equal(testBase) || got.CommentCursor == nil || !got.CommentCursor.Equal(comment) {
		t.Fatalf("reopened tracker = %+v, %v", got, err)
	}
	tracker.BaseURL = "https://other.atlassian.net"
	if got, err := s.PutIssueTracker(ctx, tracker); err != nil || got.Cursor != nil || got.CommentCursor != nil {
		t.Fatalf("retargeted tracker = %+v, %v", got, err)
	}
}
