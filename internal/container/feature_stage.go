package container

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The features stage is an image between the project's base and the agent
// layer: delta-agent-project-features:<hash of the base, the features,
// their options and pins>. It is built from a private folder holding each
// downloaded feature, an env file of its options and the wrapper that runs
// its install.sh, as the Dev Containers CLI lays them out
// (devcontainer-features-install.sh, devcontainer-features.env and
// devcontainer-features.builtin.env with _REMOTE_USER and _CONTAINER_USER),
// so feature scripts find what they expect. Each feature's containerEnv is
// set before its install, and stays in the image. The image is labelled
// with what was installed (LabelFeatures): each feature's version and the
// digest it came from, and what it asked for that task containers do not
// give.

// featureStageVersion is part of a features image's name: a Delta Agent
// release that changes how features are installed installs them again.
const featureStageVersion = 1

// LabelFeatures is the label of a features image, and so of the project
// image on it: a FeatureRecord in JSON.
const LabelFeatures = "dev.platform.features"

// featureBuild is a plan's features stage.
type featureBuild struct {
	projectDir string
	definition string
	// image is the stage's tag.
	image    string
	features []Feature
	order    []string
	lock     map[string]lockPin
	// remoteUser and containerUser are the definition's; empty takes the
	// base image's.
	remoteUser, containerUser string
}

// featuresTag names the features stage on base.
func featuresTag(base string, fb *featureBuild) string {
	return ProjectImageRepo + "-features:" + shortHash("base "+base+"\n"+featureSetHash(fb))
}

// FeatureRecord is what a features image records about its install.
type FeatureRecord struct {
	Features []InstalledFeature `json:"features"`
	// Notes say what of the features task containers do not give.
	Notes []string `json:"notes,omitempty"`
	// NotesMsg words each note for the panel, aligned with Notes. An image
	// built before this field existed has none.
	NotesMsg []*i18n.Msg `json:"notes_msg,omitempty"`
}

// InstalledFeature is one installed feature, in install order.
type InstalledFeature struct {
	// Ref is the reference as the definition (or the feature depending on
	// it) writes it.
	Ref string `json:"ref"`
	// ID and Version are the feature's own, from devcontainer-feature.json.
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	// Resolved is the digest reference or URL it was downloaded from;
	// Integrity the sha256 of its content. Empty for a local feature.
	Resolved  string `json:"resolved,omitempty"`
	Integrity string `json:"integrity,omitempty"`
	// Dependency is set for a feature installed because another depends
	// on it.
	Dependency bool `json:"dependency,omitempty"`
}

// ImageFeatures reads the features image's record; nil when image has
// none.
func ImageFeatures(ctx context.Context, r Runtime, image string) (*FeatureRecord, error) {
	v, err := imageLabel(ctx, r, image, LabelFeatures)
	if err != nil || v == "" {
		return nil, err
	}
	var rec FeatureRecord
	if err := json.Unmarshal([]byte(v), &rec); err != nil {
		return nil, fmt.Errorf("label %s: %w", LabelFeatures, err)
	}
	return &rec, nil
}

// featureMeta is the part of devcontainer-feature.json Delta Agent reads.
type featureMeta struct {
	ID            string
	Version       string
	Name          string
	Defaults      map[string]any
	ContainerEnv  map[string]string
	InstallsAfter []string
	DependsOn     map[string]json.RawMessage
	// Asks are what the feature asks of the running container; Lifecycle
	// its lifecycle commands. Neither is given.
	Asks      []string
	Lifecycle []string
}

// featureIDRE is a feature id as the specification allows it.
var featureIDRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// readFeatureMeta reads a downloaded feature's devcontainer-feature.json.
func readFeatureMeta(dir *os.Root) (featureMeta, error) {
	var m featureMeta
	info, err := dir.Stat("devcontainer-feature.json")
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxDefinitionBytes {
		return m, errors.New("it has no devcontainer-feature.json")
	}
	raw, err := dir.ReadFile("devcontainer-feature.json")
	if err != nil {
		return m, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(StripJSONC(raw), &top); err != nil || top == nil {
		return m, fmt.Errorf("its devcontainer-feature.json is not a JSON object: %v", err)
	}
	if err := member(top, "id", &m.ID); err != nil {
		return m, err
	}
	if !featureIDRE.MatchString(m.ID) {
		return m, fmt.Errorf("its id %q is not a feature id", m.ID)
	}
	for key, dst := range map[string]any{
		"version": &m.Version, "name": &m.Name, "containerEnv": &m.ContainerEnv,
		"installsAfter": &m.InstallsAfter, "dependsOn": &m.DependsOn,
	} {
		if err := member(top, key, dst); err != nil {
			return m, fmt.Errorf("its devcontainer-feature.json: %w", err)
		}
	}
	var options map[string]struct {
		Default json.RawMessage `json:"default"`
	}
	if err := member(top, "options", &options); err != nil {
		return m, fmt.Errorf("its devcontainer-feature.json: %w", err)
	}
	m.Defaults = map[string]any{}
	for k, o := range options {
		var v any
		if len(o.Default) > 0 && json.Unmarshal(o.Default, &v) == nil && v != nil {
			m.Defaults[k] = v
		}
	}
	// init needs no note: task containers always run with --init.
	var privileged bool
	_ = member(top, "privileged", &privileged)
	if privileged {
		m.Asks = append(m.Asks, "privileged")
	}
	for _, key := range []string{"capAdd", "securityOpt", "mounts"} {
		var list []json.RawMessage
		if member(top, key, &list) == nil && len(list) > 0 {
			m.Asks = append(m.Asks, key)
		}
	}
	var entrypoint string
	if member(top, "entrypoint", &entrypoint) == nil && strings.TrimSpace(entrypoint) != "" {
		m.Asks = append(m.Asks, "entrypoint")
	}
	m.Lifecycle = present(top, lifecycleCommands)
	return m, nil
}

// featureNode is a downloaded feature.
type featureNode struct {
	f          Feature
	meta       featureMeta
	folder     string
	got        fetched
	dependency bool
	deps       []string
}

func (n *featureNode) label() string {
	if n.meta.Version != "" {
		return n.meta.ID + " " + n.meta.Version
	}
	return n.meta.ID
}

// fetchFeatures downloads fb's features, and the features they depend on,
// into dir: one folder each. logins has the registry logins a private
// feature is downloaded with; nil asks every registry anonymously.
func fetchFeatures(ctx context.Context, fb *featureBuild, logins RegistryLogins, dir *os.Root, out io.Writer) ([]*featureNode, error) {
	reg := newRegistry(logins)
	type queued struct {
		f          Feature
		dependency bool
	}
	var queue []queued
	for _, f := range fb.features {
		queue = append(queue, queued{f: f})
	}
	seen := map[string]bool{}
	var nodes []*featureNode
	for len(queue) > 0 {
		q := queue[0]
		queue = queue[1:]
		opts, _ := json.Marshal(q.f.options)
		if id := q.f.key() + " " + string(opts); seen[id] {
			continue
		} else {
			seen[id] = true
		}
		if len(nodes) >= maxFeatures {
			return nil, fmt.Errorf("more than %d features, dependencies included", maxFeatures)
		}
		n, err := fetchFeature(ctx, reg, fb, q.f, len(nodes), dir)
		if err != nil {
			return nil, fmt.Errorf("feature %s: %w", q.f.Ref, err)
		}
		n.dependency = q.dependency
		nodes = append(nodes, n)
		where := n.got.resolved
		if where == "" {
			where = n.f.dir
		}
		if n.got.user != "" {
			where += " (with the registry login of " + n.got.user + ")"
		}
		fmt.Fprintf(out, "   %s: %s from %s\n", q.f.Ref, n.label(), where)
		for _, ref := range sortedKeys(n.meta.DependsOn) {
			df, err := parseFeatureRef(ref, "")
			if err != nil {
				return nil, fmt.Errorf("feature %s depends on %w", q.f.Ref, err)
			}
			if pin, ok := fb.lock[df.Ref]; ok {
				if err := checkPin(df, pin); err != nil {
					return nil, fmt.Errorf("devcontainer-lock.json: %w", err)
				}
			}
			o, install, err := featureOptions(n.meta.DependsOn[ref])
			if err != nil {
				return nil, fmt.Errorf("feature %s depends on %s: %w", q.f.Ref, ref, err)
			}
			if !install {
				continue
			}
			df.options = o
			n.deps = append(n.deps, df.key())
			queue = append(queue, queued{f: df, dependency: true})
		}
	}
	return nodes, nil
}

// fetchFeature downloads one feature into a folder of dir.
func fetchFeature(ctx context.Context, reg *registry, fb *featureBuild, f Feature, index int, dir *os.Root) (*featureNode, error) {
	tmp := fmt.Sprintf("download-%d", index)
	if err := dir.Mkdir(tmp, 0o755); err != nil {
		return nil, err
	}
	sub, err := dir.OpenRoot(tmp)
	if err != nil {
		return nil, err
	}
	defer sub.Close()
	fctx, cancel := context.WithTimeout(ctx, featureRequestTimeout)
	defer cancel()
	pin := fb.lock[f.Ref]
	var got fetched
	switch f.kind {
	case featureOCI:
		got, err = reg.fetchOCI(fctx, f, pinnedDigest(f, pin), pin.Integrity, sub)
	case featureTarball:
		got, err = fetchTarball(fctx, f, pin.Integrity, sub)
	case featureLocal:
		err = copyLocalFeature(fb.projectDir, f.dir, sub)
	default:
		err = fmt.Errorf("unknown feature kind %q", f.kind)
	}
	if err != nil {
		return nil, err
	}
	meta, err := readFeatureMeta(sub)
	if err != nil {
		return nil, err
	}
	if info, err := sub.Lstat("install.sh"); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("it has no install.sh")
	}
	folder := fmt.Sprintf("%d-%s", index, strings.ToLower(meta.ID))
	if err := dir.Rename(tmp, folder); err != nil {
		return nil, err
	}
	return &featureNode{f: f, meta: meta, folder: folder, got: got}, nil
}

// orderFeatures is the install order: a feature after those it depends on
// and those it installs after (when present), in rounds; in each round the
// features overrideFeatureInstallOrder lists first come first, the rest by
// reference.
func orderFeatures(nodes []*featureNode, override []string) ([]*featureNode, error) {
	byKey := map[string][]*featureNode{}
	for _, n := range nodes {
		byKey[n.f.key()] = append(byKey[n.f.key()], n)
	}
	prio := map[string]int{}
	for i, k := range override {
		if _, ok := prio[k]; !ok {
			prio[k] = len(override) - i
		}
	}
	preds := map[*featureNode][]*featureNode{}
	for _, n := range nodes {
		after := append([]string{}, n.deps...)
		for _, ref := range n.meta.InstallsAfter {
			after = append(after, featureKey(ref, ""))
		}
		for _, k := range after {
			for _, p := range byKey[k] {
				if p != n {
					preds[n] = append(preds[n], p)
				}
			}
		}
	}
	done := map[*featureNode]bool{}
	var out []*featureNode
	for len(out) < len(nodes) {
		var ready []*featureNode
		for _, n := range nodes {
			if done[n] {
				continue
			}
			ok := true
			for _, p := range preds[n] {
				if !done[p] {
					ok = false
					break
				}
			}
			if ok {
				ready = append(ready, n)
			}
		}
		if len(ready) == 0 {
			var left []string
			for _, n := range nodes {
				if !done[n] {
					left = append(left, n.f.Ref)
				}
			}
			return nil, fmt.Errorf("features depend on each other in a circle: %s", strings.Join(left, ", "))
		}
		top := 0
		for _, n := range ready {
			top = max(top, prio[n.f.key()])
		}
		var round []*featureNode
		for _, n := range ready {
			if prio[n.f.key()] == top {
				round = append(round, n)
			}
		}
		sort.SliceStable(round, func(i, j int) bool { return round[i].f.Ref < round[j].f.Ref })
		for _, n := range round {
			done[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// userRE is a user name or id Delta Agent writes into a feature's environment.
var userRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$|^[0-9]{1,10}$`)

// imageUsers are the users a feature installs for: the definition's
// containerUser and remoteUser (the arguments), else those the base image's
// devcontainer.metadata label names, else the image's own user, else root.
func imageUsers(ctx context.Context, r Runtime, image, containerUser, remoteUser string) (string, string) {
	if containerUser == "" || remoteUser == "" {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		raw, err := output(pctx, r.Binary, "image", "inspect", "--format", "{{json .Config}}", image)
		cancel()
		var cfg struct {
			User   string            `json:"User"`
			Labels map[string]string `json:"Labels"`
		}
		if err == nil && json.Unmarshal(raw, &cfg) == nil {
			metaContainer, metaRemote := metadataUsers(cfg.Labels["devcontainer.metadata"])
			if containerUser == "" {
				containerUser = metaContainer
			}
			if containerUser == "" {
				containerUser, _, _ = strings.Cut(cfg.User, ":")
			}
			if remoteUser == "" {
				remoteUser = metaRemote
			}
		}
	}
	if !userRE.MatchString(containerUser) {
		containerUser = "root"
	}
	if !userRE.MatchString(remoteUser) {
		remoteUser = containerUser
	}
	return containerUser, remoteUser
}

// metadataUsers reads the users a devcontainer.metadata label names: a JSON
// array of objects (or one object), the last one naming a user winning.
func metadataUsers(label string) (containerUser, remoteUser string) {
	if strings.TrimSpace(label) == "" {
		return "", ""
	}
	type entry struct {
		ContainerUser string `json:"containerUser"`
		RemoteUser    string `json:"remoteUser"`
	}
	var entries []entry
	if json.Unmarshal([]byte(label), &entries) != nil {
		var one entry
		if json.Unmarshal([]byte(label), &one) != nil {
			return "", ""
		}
		entries = []entry{one}
	}
	for _, e := range entries {
		if e.ContainerUser != "" {
			containerUser = e.ContainerUser
		}
		if e.RemoteUser != "" {
			remoteUser = e.RemoteUser
		}
	}
	return containerUser, remoteUser
}

// safeOptionName is an option's environment variable name, as the
// specification derives it: non-word characters and a leading run of
// digits and underscores become _, the rest upper case.
func safeOptionName(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c == '_' || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			b[i] = '_'
		}
	}
	out := string(b)
	trimmed := strings.TrimLeft(out, "0123456789_")
	if trimmed != out {
		out = "_" + trimmed
	}
	return strings.ToUpper(out)
}

// shellQuote is s single-quoted for sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// optionValue is an option's value as its feature reads it.
func optionValue(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return v.String()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// dockerEnvValue is v as a double-quoted Dockerfile ENV value that keeps
// the image's variables (${PATH}) working; false when it cannot be written.
func dockerEnvValue(v string) (string, bool) {
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", false
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(v) + `"`, true
}

// featureInstallScript is the wrapper that runs one feature's install.sh
// with its options and the built-in variables, as the Dev Containers CLI
// writes it.
func featureInstallScript(n *featureNode) string {
	what := fmt.Sprintf("feature %s (%s)", n.label(), n.f.Ref)
	return `#!/bin/sh
set -e
on_exit () {
	[ $? -eq 0 ] && exit
	echo ` + shellQuote("delta-agent: "+what+" failed to install") + ` >&2
}
trap on_exit EXIT
set -a
. ../devcontainer-features.builtin.env
. ./devcontainer-features.env
set +a
echo ` + shellQuote("== installing "+what) + `
chmod +x ./install.sh
./install.sh
`
}

// featureEnvFile is one feature's options: its defaults, overridden by
// the definition's values.
func featureEnvFile(n *featureNode) string {
	values := map[string]string{}
	for k, v := range n.meta.Defaults {
		values[safeOptionName(k)] = optionValue(v)
	}
	for k, v := range n.f.options {
		values[safeOptionName(k)] = optionValue(v)
	}
	var b strings.Builder
	for _, k := range sortedKeys(values) {
		if k == "_" || k == "" {
			continue
		}
		b.WriteString(k + "=" + shellQuote(values[k]) + "\n")
	}
	return b.String()
}

// featuresDir is where the stage's files sit while it builds.
const featuresDir = "/tmp/dev-container-features"

// featureDockerfile is the features stage's Dockerfile, and what it
// records.
func featureDockerfile(base string, nodes []*featureNode) (string, FeatureRecord) {
	var rec FeatureRecord
	var b strings.Builder
	b.WriteString("# Delta Agent's devcontainer features stage: the definition's features installed on\n" +
		"# the project's base image. Generated.\n")
	b.WriteString("FROM " + base + "\nUSER root\n")
	b.WriteString("COPY --chown=0:0 devcontainer-features.builtin.env " + featuresDir + "/devcontainer-features.builtin.env\n")
	b.WriteString(`RUN set -e; f=` + featuresDir + `/devcontainer-features.builtin.env; . "$f"; \
    home() { { command -v getent >/dev/null 2>&1 && getent passwd "$1" || grep -E "^$1:|^[^:]*:[^:]*:$1:" /etc/passwd || true; } | head -n 1 | cut -d: -f6; }; \
    printf '_CONTAINER_USER_HOME=%s\n_REMOTE_USER_HOME=%s\n' "$(home "$_CONTAINER_USER")" "$(home "$_REMOTE_USER")" >> "$f"
`)
	for _, n := range nodes {
		var env []string
		var skipped []string
		for _, k := range sortedKeys(n.meta.ContainerEnv) {
			v, ok := dockerEnvValue(n.meta.ContainerEnv[k])
			if !ok || !envNameRE.MatchString(k) {
				skipped = append(skipped, k)
				continue
			}
			env = append(env, k+"="+v)
		}
		if len(env) > 0 {
			b.WriteString("ENV " + strings.Join(env, " ") + "\n")
		}
		dest := featuresDir + "/" + n.folder
		b.WriteString("COPY --chown=0:0 " + n.folder + " " + dest + "\n")
		b.WriteString("RUN chmod -R 0755 " + dest + " && cd " + dest +
			" && ./devcontainer-features-install.sh && rm -rf " + dest + "\n")

		rec.Features = append(rec.Features, InstalledFeature{
			Ref: n.f.Ref, ID: n.meta.ID, Version: n.meta.Version,
			Resolved: n.got.resolved, Integrity: n.got.integrity, Dependency: n.dependency,
		})
		if len(n.meta.Asks) > 0 {
			rec.addNote(msgFeatureNoteAsks, i18n.Args{
				"feature": n.meta.ID,
				"asks":    i18n.List(msgNoteList, n.meta.Asks),
			})
		}
		if len(n.meta.Lifecycle) > 0 {
			rec.addNote(msgFeatureNoteLifecycle, i18n.Args{
				"feature":  n.meta.ID,
				"commands": i18n.List(msgNoteList, n.meta.Lifecycle),
			})
		}
		if len(skipped) > 0 {
			rec.addNote(msgFeatureNoteVariables, i18n.Args{
				"feature":   n.meta.ID,
				"variables": i18n.List(msgNoteList, skipped),
			})
		}
	}
	b.WriteString("RUN rm -rf " + featuresDir + "\n")
	return b.String(), rec
}

// buildFeatures makes plan's features stage: the base is pulled when
// missing (with its registry's stored login, Pull), the features
// downloaded and checked, then installed by the engine's build.
func buildFeatures(ctx context.Context, r Runtime, plan ImagePlan, opts BuildOptions, out io.Writer) error {
	fb := plan.features
	if opts.ScratchDir == "" {
		return errors.New("no folder to download the features into")
	}
	ok, err := ImageExists(ctx, r, plan.Base)
	if err != nil {
		return fmt.Errorf("inspect image %s: %w", plan.Base, err)
	}
	if !ok {
		opts.Out = out
		if err := Pull(ctx, r, plan.Base, opts); err != nil {
			return err
		}
	}
	containerUser, remoteUser := imageUsers(ctx, r, plan.Base, fb.containerUser, fb.remoteUser)
	if err := os.MkdirAll(opts.ScratchDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(opts.ScratchDir, "features-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dir, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer dir.Close()

	fmt.Fprintf(out, "== downloading the features of %s\n", plan.Definition)
	nodes, err := fetchFeatures(ctx, fb, opts.Logins, dir, out)
	if err != nil {
		return err
	}
	nodes, err = orderFeatures(nodes, fb.order)
	if err != nil {
		return err
	}
	dockerfile, rec := featureDockerfile(plan.Base, nodes)
	files := map[string]string{
		"Dockerfile": dockerfile,
		"devcontainer-features.builtin.env": "_CONTAINER_USER=" + shellQuote(containerUser) + "\n" +
			"_REMOTE_USER=" + shellQuote(remoteUser) + "\n",
	}
	for _, n := range nodes {
		files[n.folder+"/devcontainer-features.env"] = featureEnvFile(n)
		files[n.folder+"/devcontainer-features-install.sh"] = featureInstallScript(n)
	}
	for name, content := range files {
		if err := dir.WriteFile(filepath.FromSlash(name), []byte(content), 0o755); err != nil {
			return err
		}
	}
	label, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	args := []string{"build", "-t", fb.image, "--label", LabelFeatures + "=" + string(label), "-f", filepath.Join(tmp, "Dockerfile")}
	if opts.Pull {
		// Install scripts fetch a feature's "latest" toolchain.
		args = append(args, "--no-cache")
	}
	args = append(args, tmp)
	fmt.Fprintf(out, "== installing %d features on %s as %s (for user %s)\n", len(nodes), plan.Base, fb.image, remoteUser)
	cmd := exec.CommandContext(ctx, r.Binary, args...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("install the features of %s: %w", plan.Definition, err)
	}
	return nil
}
