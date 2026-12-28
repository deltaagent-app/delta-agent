// Package updates checks the public release manifest and compares versions.
// It uses the standard library only and is shared by the server's opt-in
// update check and `delta-agent update`.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// defaultReleasesURL is injected by release builds through -ldflags: the
// GitHub repository's releases, https://github.com/<owner>/<repo>/releases. It
// is empty in a build that cannot say where its releases live, which makes the
// update check unavailable rather than guessing an address.
var defaultReleasesURL string

func releasesURL() string { return strings.TrimRight(strings.TrimSpace(defaultReleasesURL), "/") }

// ErrNoRelease is a manifest address that answers 404. GitHub does so until a
// first stable release exists: it never serves a pre-release as the latest.
var ErrNoRelease = errors.New("no stable release is published there")

// DefaultManifestURL returns the release manifest URL built into this binary,
// or "" when the build has none.
func DefaultManifestURL() string {
	base := releasesURL()
	if base == "" {
		return ""
	}
	return base + "/latest/download/latest.json"
}

// ReleaseManifest describes the release version names, from the addresses built
// into this binary and without a request. It reports false when manifestURL is
// not the address this build was released with, since only there does it know
// where a release's files are. ReleasedAt is unknown and stays zero.
func ReleaseManifest(manifestURL, version string) (Manifest, bool) {
	base := releasesURL()
	if base == "" || manifestURL != DefaultManifestURL() {
		return Manifest{}, false
	}
	return Manifest{
		Version:    version,
		ReleaseURL: base + "/tag/v" + version,
		InstallURL: base + "/download/v" + version + "/install.sh",
	}, true
}

// maxManifestBytes bounds the release manifest response. The manifest is a
// handful of fields; anything larger is not one.
const maxManifestBytes = 64 << 10

// Manifest is the latest stable release: the latest.json scripts/release.sh
// attaches to it, which GitHub serves at releases/latest/download/latest.json.
type Manifest struct {
	Version    string    `json:"version"`
	ReleasedAt time.Time `json:"released_at"`
	ReleaseURL string    `json:"release_url,omitempty"`
	InstallURL string    `json:"install_url,omitempty"`
}

// Validate checks a manifest: a semantic version and optional http(s) links.
func (m Manifest) Validate() error {
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("manifest has no version")
	}
	if _, err := ParseVersion(m.Version); err != nil {
		return fmt.Errorf("manifest version: %w", err)
	}
	if err := validateHTTPURL("release_url", m.ReleaseURL); err != nil {
		return err
	}
	if err := validateHTTPURL("install_url", m.InstallURL); err != nil {
		return err
	}
	return nil
}

func validateHTTPURL(field, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("manifest %s %q must be an http(s) address", field, raw)
	}
	return nil
}

// Fetch GETs the manifest from manifestURL. It sends standard HTTP headers and
// no identifier beyond what the HTTP client itself sends.
func Fetch(ctx context.Context, client *http.Client, manifestURL string) (Manifest, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return Manifest{}, fmt.Errorf("manifest URL: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Manifest{}, fmt.Errorf("fetch release manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound {
			return Manifest{}, fmt.Errorf("fetch release manifest: HTTP 404: %w", ErrNoRelease)
		}
		return Manifest{}, fmt.Errorf("fetch release manifest: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read release manifest: %w", err)
	}
	if len(raw) > maxManifestBytes {
		return Manifest{}, fmt.Errorf("read release manifest: response exceeds %d bytes", maxManifestBytes)
	}
	return ParseManifest(raw)
}

// ParseManifest decodes and validates a manifest JSON document.
func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("parse release manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Load reads a manifest from an http(s) URL, a file:// URL or a local path.
// The CLI uses it for --manifest; the server only ever passes an http(s) URL.
func Load(ctx context.Context, client *http.Client, source string) (Manifest, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return Manifest{}, errors.New("no release manifest URL")
	}
	switch {
	case strings.HasPrefix(source, "http://"), strings.HasPrefix(source, "https://"):
		return Fetch(ctx, client, source)
	case strings.HasPrefix(source, "file://"):
		path := strings.TrimPrefix(source, "file://")
		return readManifestFile(path)
	default:
		return readManifestFile(source)
	}
}

func readManifestFile(path string) (Manifest, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read release manifest: %w", err)
	}
	if info.Size() > maxManifestBytes {
		return Manifest{}, fmt.Errorf("read release manifest: %s exceeds %d bytes", path, maxManifestBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read release manifest: %w", err)
	}
	return ParseManifest(raw)
}

// Version is a semantic version. Build metadata is ignored in comparisons.
type Version struct {
	Major, Minor, Patch int
	Pre                 []string
	Build               string
	Raw                 string
}

// ParseVersion parses a semantic version (MAJOR.MINOR.PATCH with optional
// -prerelease and +build). A leading "v" is accepted for convenience.
func ParseVersion(s string) (Version, error) {
	raw := strings.TrimSpace(s)
	if len(raw) > 1 && raw[0] == 'v' && raw[1] >= '0' && raw[1] <= '9' {
		raw = raw[1:]
	}
	v := Version{Raw: raw}
	if raw == "" {
		return Version{}, errors.New("version is empty")
	}
	core := raw
	if i := strings.IndexByte(core, '+'); i >= 0 {
		v.Build = core[i+1:]
		if err := validateIdentifiers(v.Build, true); err != nil {
			return Version{}, fmt.Errorf("version %q: %w", s, err)
		}
		core = core[:i]
	}
	if i := strings.IndexByte(core, '-'); i >= 0 {
		pre := core[i+1:]
		if err := validateIdentifiers(pre, false); err != nil {
			return Version{}, fmt.Errorf("version %q: %w", s, err)
		}
		v.Pre = strings.Split(pre, ".")
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("version %q is not MAJOR.MINOR.PATCH", s)
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" || !allDigits(p) {
			return Version{}, fmt.Errorf("version %q is not MAJOR.MINOR.PATCH", s)
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Version{}, fmt.Errorf("version %q has an invalid number", s)
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	return v, nil
}

func validateIdentifiers(s string, isBuild bool) error {
	if s == "" {
		return errors.New("empty version suffix")
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return errors.New("empty version identifier")
		}
		for _, r := range id {
			if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' {
				continue
			}
			return fmt.Errorf("invalid character %q", r)
		}
		if !isBuild && allDigits(id) && len(id) > 1 && id[0] == '0' {
			return fmt.Errorf("numeric identifier %q has a leading zero", id)
		}
	}
	return nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Compare returns -1, 0 or 1 as a is older than, equal to or newer than b.
func Compare(a, b string) (int, error) {
	va, err := ParseVersion(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseVersion(b)
	if err != nil {
		return 0, err
	}
	for _, pair := range [][2]int{{va.Major, vb.Major}, {va.Minor, vb.Minor}, {va.Patch, vb.Patch}} {
		if pair[0] < pair[1] {
			return -1, nil
		}
		if pair[0] > pair[1] {
			return 1, nil
		}
	}
	return comparePre(va.Pre, vb.Pre), nil
}

// IsNewer reports whether latest is a newer semantic version than current.
func IsNewer(latest, current string) (bool, error) {
	c, err := Compare(latest, current)
	if err != nil {
		return false, err
	}
	return c > 0, nil
}

func comparePre(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return 1 // a release is newer than a pre-release of the same version
	case len(b) == 0:
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := a[i], b[i]
		xn, yn := allDigits(x), allDigits(y)
		switch {
		case xn && yn:
			// Numeric identifiers compare by value; lengths avoid overflow.
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(x) != len(y) {
				if len(x) < len(y) {
					return -1
				}
				return 1
			}
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
		case xn != yn:
			if xn {
				return -1 // numeric identifiers have lower precedence
			}
			return 1
		default:
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
