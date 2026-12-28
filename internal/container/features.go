package container

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// Dev Container Features (containers.dev/implementors/features) are install
// scripts a devcontainer.json lists under "features": a folder with
// devcontainer-feature.json and install.sh, published to an OCI registry
// (ghcr.io/devcontainers/features/go:1), as a tarball at an https URL, or
// kept in the repository next to the definition (./my-feature). Many
// definitions get their toolchain from them.
//
// Delta Agent installs them as the Dev Containers CLI does, in a build stage
// between the project's base image and the agent layer (feature_stage.go):
// the server downloads each feature and checks it against its digest
// (feature_fetch.go), and the engine's build runs its install.sh as root in
// a build container, never on the host. A devcontainer-lock.json next to
// the definition pins each feature to the digest it records. What a
// feature asks of the running container (privileged, capAdd, mounts, an
// entrypoint, lifecycle commands) is not granted: Delta Agent decides how a
// task container runs.

// Feature reference kinds.
const (
	featureOCI     = "oci"
	featureTarball = "tarball"
	featureLocal   = "local"
)

// Feature is one feature a definition, or a feature it depends on,
// installs.
type Feature struct {
	// Ref is the reference as the definition writes it.
	Ref string

	kind string
	// registry, repository and tag or digest of an OCI reference.
	registry, repository, tag, digest string
	// url of a tarball.
	url string
	// dir is a local feature's folder, relative to the project.
	dir string
	// options are the definition's option values: strings, booleans and
	// numbers.
	options map[string]any
	// content hashes a local feature's files, so an edit makes a new image.
	content string
}

// key identifies the feature regardless of its version, as installsAfter
// and overrideFeatureInstallOrder name it.
func (f Feature) key() string {
	switch f.kind {
	case featureOCI:
		return strings.ToLower(f.registry + "/" + f.repository)
	case featureLocal:
		return "./" + f.dir
	}
	return f.url
}

// lockPin is a feature's entry in devcontainer-lock.json: resolved is the
// digest reference (registry/repository@sha256:…) or the tarball's URL,
// integrity the sha256 of its content.
type lockPin struct {
	Version   string `json:"version"`
	Resolved  string `json:"resolved"`
	Integrity string `json:"integrity"`
}

var (
	// ociFeatureRE is registry/repository[:tag][@digest]. The registry is
	// a host name with a dot or a port, or localhost; anything else is one
	// of the deprecated forms (owner/repo/feature@version, a bare name).
	ociFeatureRE = regexp.MustCompile(`^([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*(?::[0-9]{1,5})?)/` +
		`([a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*)` +
		`(?::([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}))?(?:@(sha256:[a-f0-9]{64}))?$`)
	digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	// urlCharsRE keeps a tarball URL free of quotes, spaces and controls.
	urlCharsRE = regexp.MustCompile(`^[A-Za-z0-9._~:/?#\[\]@!$&()*+,;=%-]+$`)
)

// maxFeatures caps the features one image installs, dependencies included.
const maxFeatures = 48

// parseFeatureRef reads a feature reference. dir is the definition's
// folder, which a local reference is relative to.
func parseFeatureRef(ref, dir string) (Feature, error) {
	ref = strings.TrimSpace(ref)
	f := Feature{Ref: ref}
	switch {
	case ref == "":
		return f, errors.New("a feature has an empty reference")
	case strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../"):
		if dir == "" {
			return f, fmt.Errorf("%q: only a definition can name a local feature", ref)
		}
		p, err := definitionPath(dir, ref)
		if err != nil {
			return f, fmt.Errorf("feature %w", err)
		}
		f.kind, f.dir = featureLocal, p
		return f, nil
	case strings.HasPrefix(ref, "https://"):
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || u.User != nil || len(ref) > 2048 || !urlCharsRE.MatchString(ref) {
			return f, fmt.Errorf("feature %q is not a URL Delta Agent fetches", ref)
		}
		f.kind, f.url = featureTarball, ref
		return f, nil
	case strings.HasPrefix(ref, "http://"):
		return f, fmt.Errorf("feature %q: Delta Agent fetches features over https only", ref)
	}
	m := ociFeatureRE.FindStringSubmatch(ref)
	if m == nil || !(strings.ContainsAny(m[1], ".:") || m[1] == "localhost") {
		return f, fmt.Errorf("feature %q is not an OCI reference (ghcr.io/devcontainers/features/go:1), "+
			"an https URL or a ./folder; Delta Agent does not install the deprecated short forms", ref)
	}
	f.kind, f.registry, f.repository, f.tag, f.digest = featureOCI, m[1], m[2], m[3], m[4]
	if f.tag == "" && f.digest == "" {
		f.tag = "latest"
	}
	return f, nil
}

// featureKey is ref without its version, as installsAfter and
// overrideFeatureInstallOrder write it; dir is the definition's folder, for
// a local feature.
func featureKey(ref, dir string) string {
	if f, err := parseFeatureRef(ref, dir); err == nil {
		return f.key()
	}
	return strings.TrimSpace(ref)
}

// featureOptions reads the value a definition gives a feature: true, null
// or {} installs it with its defaults, a string sets its version option,
// an object sets options; false leaves it out.
func featureOptions(raw json.RawMessage) (map[string]any, bool, error) {
	raw = bytes.TrimSpace(raw)
	switch string(raw) {
	case "", "null", "true":
		return map[string]any{}, true, nil
	case "false":
		return nil, false, nil
	}
	var version string
	if json.Unmarshal(raw, &version) == nil {
		return map[string]any{"version": version}, true, nil
	}
	var opts map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&opts); err != nil || opts == nil {
		return nil, false, errors.New("options must be an object, a version string or true")
	}
	for k, v := range opts {
		switch v.(type) {
		case string, bool, json.Number:
		default:
			return nil, false, fmt.Errorf("option %q must be a string, a boolean or a number", k)
		}
	}
	return opts, true, nil
}

// readFeatures reads the definition's features, its install order and its
// lockfile. root, when not nil, is the project: local features are hashed
// and the lockfile read through it.
func (d *Devcontainer) readFeatures(top map[string]json.RawMessage, root *os.Root) error {
	var features map[string]json.RawMessage
	if err := member(top, "features", &features); err != nil {
		return err
	}
	var order []string
	if err := member(top, "overrideFeatureInstallOrder", &order); err != nil {
		return err
	}
	dir := path.Dir(d.Path)
	var off []string
	for _, ref := range sortedKeys(features) {
		f, err := parseFeatureRef(ref, dir)
		if err != nil {
			return err
		}
		opts, install, err := featureOptions(features[ref])
		if err != nil {
			return fmt.Errorf("feature %s: %w", ref, err)
		}
		if !install {
			off = append(off, ref)
			continue
		}
		f.options = opts
		if f.kind == featureLocal {
			if root == nil {
				return fmt.Errorf("feature %s cannot be read", ref)
			}
			if f.content, err = hashLocalFeature(root, f.dir); err != nil {
				return fmt.Errorf("feature %s: %w", ref, err)
			}
		}
		d.Features = append(d.Features, f)
	}
	if len(d.Features) > maxFeatures {
		return fmt.Errorf("it installs %d features, more than the %d Delta Agent installs", len(d.Features), maxFeatures)
	}
	if len(off) > 0 {
		d.addNote(msgNoteFeaturesOff, i18n.Args{"names": i18n.List(msgNoteList, off)})
	}
	for _, ref := range order {
		d.FeatureOrder = append(d.FeatureOrder, featureKey(ref, dir))
	}
	if len(d.Features) == 0 || root == nil {
		return nil
	}
	lock, err := readLockfile(root, lockfilePath(d.Path))
	if err != nil {
		return err
	}
	d.lock = lock
	for _, f := range d.Features {
		if pin, ok := lock[f.Ref]; ok {
			if err := checkPin(f, pin); err != nil {
				return fmt.Errorf("%s: %w", lockfilePath(d.Path), err)
			}
		}
	}
	return nil
}

// lockfilePath is the lockfile next to a definition:
// .devcontainer/devcontainer-lock.json, or .devcontainer-lock.json beside
// a .devcontainer.json.
func lockfilePath(definition string) string {
	name := "devcontainer-lock.json"
	if strings.HasPrefix(path.Base(definition), ".") {
		name = ".devcontainer-lock.json"
	}
	return path.Join(path.Dir(definition), name)
}

// readLockfile reads the pins of a devcontainer-lock.json; none when there
// is no lockfile.
func readLockfile(root *os.Root, p string) (map[string]lockPin, error) {
	raw, err := readDefinition(root, p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lock struct {
		Features map[string]lockPin `json:"features"`
	}
	if err := json.Unmarshal(StripJSONC(raw), &lock); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", p, err)
	}
	return lock.Features, nil
}

// checkPin refuses a pin that names another feature, or a digest that is
// not one.
func checkPin(f Feature, pin lockPin) error {
	if pin.Integrity != "" && !digestRE.MatchString(pin.Integrity) {
		return fmt.Errorf("the integrity of %s is not a sha256 digest", f.Ref)
	}
	switch f.kind {
	case featureOCI:
		if pin.Resolved == "" {
			return nil
		}
		repo, digest, ok := strings.Cut(pin.Resolved, "@")
		if !ok || !digestRE.MatchString(digest) {
			return fmt.Errorf("%s is pinned to %q, which is not a digest reference", f.Ref, pin.Resolved)
		}
		if !strings.EqualFold(repo, f.registry+"/"+f.repository) {
			return fmt.Errorf("%s is pinned to another feature, %s", f.Ref, repo)
		}
		if f.digest != "" && f.digest != digest {
			return fmt.Errorf("%s is pinned to %s, not the digest it names", f.Ref, digest)
		}
	case featureTarball:
		if pin.Resolved != "" && pin.Resolved != f.url {
			return fmt.Errorf("%s is pinned to another URL, %s", f.Ref, pin.Resolved)
		}
	}
	return nil
}

// pinnedDigest is the manifest digest f is fetched by: the one its
// reference names, else its lockfile pin; "" resolves its tag.
func pinnedDigest(f Feature, pin lockPin) string {
	if f.digest != "" {
		return f.digest
	}
	if _, digest, ok := strings.Cut(pin.Resolved, "@"); ok && digestRE.MatchString(digest) {
		return digest
	}
	return ""
}

// Local feature limits.
const (
	maxLocalFeatureFiles = 1000
	maxLocalFeatureBytes = 16 << 20
)

// hashLocalFeature hashes the files of a feature in the project, read
// through root so a link cannot lead out of it.
func hashLocalFeature(root *os.Root, dir string) (string, error) {
	sub, err := root.OpenRoot(filepath.FromSlash(dir))
	if err != nil {
		return "", fmt.Errorf("its folder %s is not in the project", dir)
	}
	defer sub.Close()
	if info, err := sub.Stat("devcontainer-feature.json"); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("its folder %s has no devcontainer-feature.json", dir)
	}
	h := sha256.New()
	files, size := 0, int64(0)
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if files++; files > maxLocalFeatureFiles {
			return fmt.Errorf("its folder %s holds more than %d files", dir, maxLocalFeatureFiles)
		}
		info, err := sub.Lstat(filepath.FromSlash(p))
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := sub.Readlink(filepath.FromSlash(p))
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link %s %s\n", p, target)
		case info.Mode().IsRegular():
			if size += info.Size(); size > maxLocalFeatureBytes {
				return fmt.Errorf("its folder %s is larger than %d bytes", dir, maxLocalFeatureBytes)
			}
			f, err := sub.Open(filepath.FromSlash(p))
			if err != nil {
				return err
			}
			fh := sha256.New()
			_, err = io.Copy(fh, io.LimitReader(f, maxLocalFeatureBytes))
			f.Close()
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "file %s %o %x\n", p, info.Mode().Perm()&0o111, fh.Sum(nil))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// featureSetHash is what a features image is made from, besides its base:
// every feature with its options and pins, the install order and the
// users. It names the image, so a changed feature list, option or pin
// installs the features again.
func featureSetHash(fb *featureBuild) string {
	h := sha256.New()
	fmt.Fprintf(h, "stage %d\nremoteUser %s\ncontainerUser %s\n", featureStageVersion, fb.remoteUser, fb.containerUser)
	for _, k := range fb.order {
		fmt.Fprintf(h, "order %s\n", k)
	}
	refs := make([]string, 0, len(fb.lock))
	for ref := range fb.lock {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		pin := fb.lock[ref]
		fmt.Fprintf(h, "lock %s %s %s\n", ref, pin.Resolved, pin.Integrity)
	}
	for _, f := range fb.features {
		opts, _ := json.Marshal(f.options) // map keys are sorted
		fmt.Fprintf(h, "feature %s\noptions %s\ncontent %s\n", f.Ref, opts, f.content)
	}
	return hex.EncodeToString(h.Sum(nil))
}
