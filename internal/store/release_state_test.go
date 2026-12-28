package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestReleaseStateFreshAndReopened(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fresh.db")

	st, err := Open(path, WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("Open fresh: %v", err)
	}
	if !st.Fresh() {
		t.Fatal("a database created by this open was not reported fresh")
	}
	rs, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState on fresh: %v", err)
	}
	if rs != (model.ReleaseState{}) {
		t.Fatalf("fresh release state = %+v, want zero", rs)
	}
	want := model.ReleaseState{
		LastRunVersion:  "1.5.0",
		LastSeenVersion: "1.4.2",
		LatestVersion:   "1.6.0",
		ReleasedAt:      testBase,
		ReleaseURL:      "https://example.test/releases/v1.6.0",
		InstallURL:      "https://example.test/install.sh",
		CheckedAt:       testBase.Add(time.Hour),
		LastError:       "",
	}
	if err := st.SaveReleaseState(ctx, want); err != nil {
		t.Fatalf("SaveReleaseState: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path, WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if reopened.Fresh() {
		t.Fatal("an existing database was reported fresh on reopen")
	}
	got, err := reopened.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState after reopen: %v", err)
	}
	if got.LastRunVersion != want.LastRunVersion || got.LastSeenVersion != want.LastSeenVersion ||
		got.LatestVersion != want.LatestVersion || got.ReleaseURL != want.ReleaseURL ||
		got.InstallURL != want.InstallURL || got.LastError != want.LastError ||
		!got.ReleasedAt.Equal(want.ReleasedAt) || !got.CheckedAt.Equal(want.CheckedAt) {
		t.Fatalf("release state after reopen = %+v, want %+v", got, want)
	}
}

func TestMigration0086UpgradesExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-release.db")
	db := openSchema(t, path, 85)
	if err := db.Close(); err != nil {
		t.Fatalf("close v85 db: %v", err)
	}

	st, err := Open(path, WithMigrationBackups(0))
	if err != nil {
		t.Fatalf("Open upgraded: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if st.Fresh() {
		t.Fatal("an upgraded database was reported fresh")
	}
	rs, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState after upgrade: %v", err)
	}
	if rs != (model.ReleaseState{}) {
		t.Fatalf("upgraded release state = %+v, want zero row", rs)
	}
	want := model.ReleaseState{
		LastRunVersion:  "1.5.0",
		LastSeenVersion: "1.4.0",
		LatestVersion:   "1.5.0",
		CheckedAt:       testBase,
	}
	if err := st.SaveReleaseState(ctx, want); err != nil {
		t.Fatalf("SaveReleaseState after upgrade: %v", err)
	}
	got, err := st.GetReleaseState(ctx)
	if err != nil {
		t.Fatalf("GetReleaseState: %v", err)
	}
	if got.LastRunVersion != "1.5.0" || got.LastSeenVersion != "1.4.0" ||
		got.LatestVersion != "1.5.0" || !got.CheckedAt.Equal(testBase) || !got.ReleasedAt.IsZero() {
		t.Fatalf("release state = %+v", got)
	}
}
