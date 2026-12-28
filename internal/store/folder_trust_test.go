package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestFolderTrustLifecycleAndProjectDelete(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	repoA := t.TempDir()
	repoB := t.TempDir()
	projA, err := st.CreateProject(ctx, model.Project{Name: "Alpha", Path: repoA})
	if err != nil {
		t.Fatal(err)
	}
	projB, err := st.CreateProject(ctx, model.Project{Name: "Beta", Path: repoB})
	if err != nil {
		t.Fatal(err)
	}

	if has, err := st.HasFolderTrust(ctx, projA.ID, "agy", repoA); err != nil || has {
		t.Fatalf("initial HasFolderTrust = %v, %v; want false, nil", has, err)
	}

	created, err := st.GrantFolderTrust(ctx, projA.ID, "agy", repoA, time.Now().UTC())
	if err != nil || !created {
		t.Fatalf("first GrantFolderTrust = %v, %v; want true, nil", created, err)
	}
	created, err = st.GrantFolderTrust(ctx, projA.ID, "agy", repoA, time.Now().UTC())
	if err != nil || created {
		t.Fatalf("second GrantFolderTrust = %v, %v; want false, nil", created, err)
	}

	// Strictly scoped by (project_id, agent_kind, repo_path).
	for _, tc := range []struct {
		name      string
		projectID string
		agent     string
		repo      string
		want      bool
	}{
		{"match", projA.ID, "agy", repoA, true},
		{"other project", projB.ID, "agy", repoA, false},
		{"other agent", projA.ID, "claude", repoA, false},
		{"other repo", projA.ID, "agy", repoB, false},
		{"empty project", "", "agy", repoA, false},
	} {
		got, err := st.HasFolderTrust(ctx, tc.projectID, tc.agent, tc.repo)
		if err != nil || got != tc.want {
			t.Errorf("%s: HasFolderTrust = %v, %v; want %v, nil", tc.name, got, err, tc.want)
		}
	}

	deleted, err := st.DeleteFolderTrust(ctx, projA.ID, "agy", repoA)
	if err != nil || !deleted {
		t.Fatalf("DeleteFolderTrust = %v, %v; want true, nil", deleted, err)
	}
	if has, err := st.HasFolderTrust(ctx, projA.ID, "agy", repoA); err != nil || has {
		t.Fatalf("after delete HasFolderTrust = %v, %v; want false, nil", has, err)
	}

	// Deleting a project cascades its folder_trust rows.
	if _, err := st.GrantFolderTrust(ctx, projA.ID, "agy", repoA, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProject(ctx, projA.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if has, err := st.HasFolderTrust(ctx, projA.ID, "agy", repoA); err != nil || has {
		t.Fatalf("after DeleteProject HasFolderTrust = %v, %v; want false, nil", has, err)
	}
}
