package updates

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.2", "1.4.2", 0},
		{"v1.4.2", "1.4.2", 0},
		{"1.4.3", "1.4.2", 1},
		{"1.5.0", "1.4.9", 1},
		{"2.0.0", "1.9.9", 1},
		{"1.4.2", "1.4.3", -1},
		{"1.5.0-rc.1", "1.5.0", -1},
		{"1.5.0", "1.5.0-rc.1", 1},
		{"1.5.0-rc.1", "1.5.0-rc.2", -1},
		{"1.5.0-rc.10", "1.5.0-rc.2", 1},
		{"1.5.0-alpha", "1.5.0-alpha.1", -1},
		{"1.5.0-1", "1.5.0-alpha", -1},
		{"1.5.0+build.1", "1.5.0+build.2", 0},
		{"1.5.0-rc.1+build", "1.5.0-rc.1", 0},
		{"1.5.0-dev.2+gabc", "1.5.0", -1},
		{"0.0.0-dev", "1.0.0", -1},
	}
	for _, c := range cases {
		got, err := Compare(c.a, c.b)
		if err != nil {
			t.Errorf("Compare(%q, %q): %v", c.a, c.b, err)
			continue
		}
		if got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	for _, bad := range []string{"", "1.2", "1.2.3.4", "1.2.x", "1.2.3-", "1.2.3-01", "1.2.3-rc..1", "1.2.3+a b"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("ParseVersion(%q) succeeded", bad)
		}
	}
}

func TestFetchManifest(t *testing.T) {
	const body = `{"version":"1.5.0","released_at":"2026-12-20T10:00:00Z","release_url":"https://github.com/g/p/releases/tag/v1.5.0","install_url":"https://github.com/g/p/releases/download/v1.5.0/install.sh"}`
	var gotReq *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	m, err := Fetch(context.Background(), srv.Client(), srv.URL+"/latest.json")
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "1.5.0" || !m.ReleasedAt.Equal(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)) ||
		m.InstallURL != "https://github.com/g/p/releases/download/v1.5.0/install.sh" {
		t.Errorf("manifest = %+v", m)
	}
	if gotReq.Method != http.MethodGet || gotReq.Header.Get("Accept") != "application/json" {
		t.Errorf("request = %s Accept %q", gotReq.Method, gotReq.Header.Get("Accept"))
	}

	up, err := IsNewer(m.Version, "1.4.2")
	if err != nil || !up {
		t.Errorf("1.5.0 is newer than 1.4.2: %v %v", up, err)
	}
}

func TestFetchManifestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/404":
			http.NotFound(w, r)
		case "/bad-version":
			_, _ = w.Write([]byte(`{"version":"not-a-version"}`))
		case "/bad-url":
			_, _ = w.Write([]byte(`{"version":"1.5.0","install_url":"file:///etc/passwd"}`))
		case "/large":
			_, _ = w.Write([]byte(`{"version":"1.5.0","release_url":"` + strings.Repeat("a", maxManifestBytes+10) + `"}`))
		case "/invalid-json":
			_, _ = w.Write([]byte(`{`))
		}
	}))
	defer srv.Close()
	for _, path := range []string{"/404", "/bad-version", "/bad-url", "/large", "/invalid-json"} {
		if _, err := Fetch(context.Background(), srv.Client(), srv.URL+path); err == nil {
			t.Errorf("Fetch(%s) succeeded", path)
		} else if errors.Is(err, ErrNoRelease) != (path == "/404") {
			t.Errorf("Fetch(%s) = %v", path, err)
		}
	}
}

// The addresses follow GitHub's release layout.
func TestReleaseAddresses(t *testing.T) {
	defer func(old string) { defaultReleasesURL = old }(defaultReleasesURL)
	defaultReleasesURL = ""
	if got := DefaultManifestURL(); got != "" {
		t.Errorf("manifest URL of a build without releases = %q", got)
	}
	if _, ok := ReleaseManifest("", "1.5.0"); ok {
		t.Error("a build without releases names one")
	}
	defaultReleasesURL = "https://github.com/g/p/releases"
	manifestURL := DefaultManifestURL()
	if want := "https://github.com/g/p/releases/latest/download/latest.json"; manifestURL != want {
		t.Errorf("manifest URL = %q, want %q", manifestURL, want)
	}
	m, ok := ReleaseManifest(manifestURL, "1.5.0-rc.2")
	if !ok || m.Validate() != nil || m.Version != "1.5.0-rc.2" ||
		m.ReleaseURL != "https://github.com/g/p/releases/tag/v1.5.0-rc.2" ||
		m.InstallURL != "https://github.com/g/p/releases/download/v1.5.0-rc.2/install.sh" {
		t.Errorf("release manifest = %+v, %v", m, ok)
	}
	if _, ok := ReleaseManifest("https://mirror.example/latest.json", "1.5.0"); ok {
		t.Error("another manifest address names this build's releases")
	}
}

func TestLoadLocalManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.json")
	if err := os.WriteFile(path, []byte(`{"version":"1.5.0","released_at":"2026-12-20T10:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{path, "file://" + path} {
		m, err := Load(context.Background(), nil, source)
		if err != nil || m.Version != "1.5.0" {
			t.Errorf("Load(%q) = %+v, %v", source, m, err)
		}
	}
	if _, err := Load(context.Background(), nil, ""); err == nil {
		t.Error("empty source succeeded")
	}
}

func TestChangelogSection(t *testing.T) {
	changelog := `# Changelog

Intro text.

## Unreleased

- Not out yet.

## [1.5.0] - 2026-12-20

### Added

- A feature.

### Upgrade notes

- Migrations 0074 and 0075.

## 1.4.2 - 2026-12-01

- A fix.
`
	if got, want := ChangelogSection(changelog, "1.5.0"), "### Added\n\n- A feature.\n\n### Upgrade notes\n\n- Migrations 0074 and 0075."; got != want {
		t.Errorf("1.5.0 =\n%s\nwant\n%s", got, want)
	}
	if got, want := ChangelogSection(changelog, "v1.4.2"), "- A fix."; got != want {
		t.Errorf("1.4.2 = %q, want %q", got, want)
	}
	if got, want := ChangelogSection(changelog, "Unreleased"), "- Not out yet."; got != want {
		t.Errorf("Unreleased = %q, want %q", got, want)
	}
	if got := ChangelogSection(changelog, "9.9.9"); got != "" {
		t.Errorf("missing version = %q", got)
	}
	if got := ChangelogSection(changelog, ""); got != "" {
		t.Errorf("empty version = %q", got)
	}
}
