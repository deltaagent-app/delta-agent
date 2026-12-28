package container

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// A repository's development container definition (devcontainer.json, the
// Dev Containers specification) names the image its toolchain lives in, the
// Dockerfile that builds it, or the Docker Compose service it runs in
// (compose.go), and the features installed on top (features.go). Delta Agent
// reads the part of it that makes an image and adds the agent CLIs on top
// (project_image.go). It never uses the parts that decide how a container
// runs (runArgs, mounts, privileged, capAdd, securityOpt, a compose
// service's ports and volumes): Delta Agent starts task containers its own
// way, and a definition in the repository is something an agent can edit.

// devcontainerPaths are where a project keeps its definition, in the order
// the specification looks. One definition in a subfolder of .devcontainer
// is used when neither exists.
var devcontainerPaths = []string{".devcontainer/devcontainer.json", ".devcontainer.json"}

// Devcontainer is what Delta Agent builds from one devcontainer.json. Paths are
// slash-separated and relative to the project folder.
type Devcontainer struct {
	// Path is the definition file.
	Path string
	// Raw is the file as read.
	Raw []byte
	// Image is the image the definition starts from, when it names one.
	Image string
	// Dockerfile and Context are set when the definition builds its image.
	Dockerfile string
	Context    string
	// Args are the build arguments, "NAME=value", sorted.
	Args []string
	// Target is the Dockerfile stage to build; empty builds the last one.
	Target string
	// ComposeFiles and Service are set for a Docker Compose definition:
	// Image or Dockerfile then come from that service.
	ComposeFiles []string
	Service      string
	// Features are the features the definition installs, by reference;
	// FeatureOrder its overrideFeatureInstallOrder, without versions.
	Features     []Feature
	FeatureOrder []string
	// RemoteUser and ContainerUser are the definition's, when they are user
	// names Delta Agent can pass to a feature's install.
	RemoteUser, ContainerUser string
	// Env are the containerEnv and remoteEnv variables (over a compose
	// service's environment), sorted by name.
	Env []EnvVar
	// Notes say what of the definition Delta Agent does not use.
	Notes []string
	// NotesMsg words each note for the panel, aligned with Notes.
	NotesMsg []*i18n.Msg
	// Unsupported is why no image can be made from the definition (neither
	// image nor Dockerfile, a compose service Delta Agent cannot build); the
	// default image is used.
	Unsupported string
	// UnsupportedMsg words Unsupported for the panel.
	UnsupportedMsg *i18n.Msg

	composeEnv []EnvVar
	// lock holds the pins of the devcontainer-lock.json, by reference.
	lock map[string]lockPin
}

// EnvVar is one variable the image sets. Value is in Dockerfile ENV syntax:
// double-quoted, with ${NAME} referring to the image's own variable.
type EnvVar struct {
	Name  string
	Value string
}

// errNoDevcontainer reports a project without a definition.
var errNoDevcontainer = errors.New("no devcontainer.json")

// FindDevcontainer reads the project's definition through root, the project
// folder. It returns errNoDevcontainer when there is none. A definition
// that cannot be read or parsed is an error; one Delta Agent cannot build is
// returned with Unsupported set.
func FindDevcontainer(root *os.Root) (*Devcontainer, error) {
	for _, p := range devcontainerPaths {
		raw, err := readDefinition(root, p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return ParseDevcontainer(p, raw, root)
	}
	subs, err := subfolderDefinitions(root)
	if err != nil {
		return nil, err
	}
	switch len(subs) {
	case 0:
		return nil, errNoDevcontainer
	case 1:
		raw, err := readDefinition(root, subs[0])
		if err != nil {
			return nil, err
		}
		return ParseDevcontainer(subs[0], raw, root)
	default:
		d := &Devcontainer{Path: ".devcontainer"}
		d.setUnsupported(msgUnsupportedManyDefinitions, i18n.Args{
			"count":       len(subs),
			"definitions": i18n.List(msgNoteList, subs),
		})
		return d, nil
	}
}

// maxDefinitionBytes caps a devcontainer.json; real ones are a few KiB.
const maxDefinitionBytes = 1 << 20

// readDefinition reads a definition file through root, which keeps a
// symlink from leading out of the project.
func readDefinition(root *os.Root, name string) ([]byte, error) {
	info, err := root.Stat(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", name)
	}
	if info.Size() > maxDefinitionBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, maxDefinitionBytes)
	}
	raw, err := root.ReadFile(filepath.FromSlash(name))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return raw, nil
}

// subfolderDefinitions lists .devcontainer/<name>/devcontainer.json files.
func subfolderDefinitions(root *os.Root) ([]string, error) {
	dir, err := root.Open(".devcontainer")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		// .devcontainer is a file, or unreadable: no subfolders.
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := ".devcontainer/" + e.Name() + "/devcontainer.json"
		if info, err := root.Stat(filepath.FromSlash(p)); err == nil && info.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// devcontainerJSON is the part of the file Delta Agent reads. Each member is
// decoded on its own, so a member Delta Agent ignores cannot fail the file.
type devcontainerBuild struct {
	Dockerfile string            `json:"dockerfile"`
	Context    string            `json:"context"`
	Args       map[string]string `json:"args"`
	Target     string            `json:"target"`
}

// ignoredRunOptions decide how a container runs; Delta Agent decides that.
var ignoredRunOptions = []string{
	"runArgs", "mounts", "privileged", "capAdd", "securityOpt", "init",
	"workspaceMount", "workspaceFolder", "overrideCommand", "shutdownAction",
}

// lifecycleCommands run in a container a development tool starts.
var lifecycleCommands = []string{
	"initializeCommand", "onCreateCommand", "updateContentCommand",
	"postCreateCommand", "postStartCommand", "postAttachCommand",
}

var (
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	targetRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// ParseDevcontainer reads one definition: p is its path in the project, raw
// its content (JSON with comments and trailing commas, as the specification
// allows). root, when not nil, is the project folder: the Dockerfile and
// build context must exist inside it.
func ParseDevcontainer(p string, raw []byte, root *os.Root) (*Devcontainer, error) {
	d := &Devcontainer{Path: p, Raw: raw}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(StripJSONC(raw), &top); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", p, err)
	}
	if top == nil {
		return nil, fmt.Errorf("%s is not a JSON object", p)
	}
	if _, ok := top["dockerComposeFile"]; ok {
		if err := d.readCompose(top, root); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	} else if err := d.readImage(top, root); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if d.Unsupported != "" {
		return d, nil
	}
	if err := d.readFeatures(top, root); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	d.readUsers(top)
	if err := d.readEnv(top); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	d.addIgnoredNotes(top)
	return d, nil
}

// readImage reads the image a definition names or the Dockerfile it builds.
func (d *Devcontainer) readImage(top map[string]json.RawMessage, root *os.Root) error {
	var image, dockerFile, context string
	var build devcontainerBuild
	if err := member(top, "image", &image); err != nil {
		return err
	}
	if err := member(top, "build", &build); err != nil {
		return err
	}
	// The specification's older spelling, still accepted.
	if err := member(top, "dockerFile", &dockerFile); err != nil {
		return err
	}
	if err := member(top, "context", &context); err != nil {
		return err
	}
	if build.Dockerfile == "" {
		build.Dockerfile = dockerFile
	}
	if build.Context == "" {
		build.Context = context
	}
	dir := path.Dir(d.Path)
	switch {
	case strings.TrimSpace(build.Dockerfile) != "":
		df, err := definitionPath(dir, build.Dockerfile)
		if err != nil {
			return fmt.Errorf("build.dockerfile %w", err)
		}
		ctxDir := build.Context
		if strings.TrimSpace(ctxDir) == "" {
			ctxDir = "."
		}
		cx, err := definitionPath(dir, ctxDir)
		if err != nil {
			return fmt.Errorf("build.context %w", err)
		}
		if root != nil {
			if info, err := root.Stat(filepath.FromSlash(df)); err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("its Dockerfile %s is not a file in the project", df)
			}
			if info, err := root.Stat(filepath.FromSlash(cx)); err != nil || !info.IsDir() {
				return fmt.Errorf("its build context %s is not a folder in the project", cx)
			}
		}
		d.Dockerfile, d.Context = df, cx
		if t := strings.TrimSpace(build.Target); t != "" {
			if !targetRE.MatchString(t) {
				return fmt.Errorf("build.target %q is not a stage name", t)
			}
			d.Target = t
		}
		var skipped []string
		for k, v := range build.Args {
			if !envNameRE.MatchString(k) {
				return fmt.Errorf("build argument %q is not a valid name", k)
			}
			if strings.Contains(v, "${") || strings.ContainsAny(v, "\r\n\x00") {
				skipped = append(skipped, k)
				continue
			}
			d.Args = append(d.Args, k+"="+v)
		}
		sort.Strings(d.Args)
		if len(skipped) > 0 {
			sort.Strings(skipped)
			d.addNote(msgNoteOmittedBuildArgs, i18n.Args{
				"names": i18n.List(msgNoteList, skipped),
			})
		}
	case strings.TrimSpace(image) != "":
		image = strings.TrimSpace(image)
		if !ValidImageRef(image) {
			return fmt.Errorf("image %q is not an image reference Delta Agent can use", image)
		}
		d.Image = image
	default:
		d.setUnsupported(msgUnsupportedNoSource, nil)
	}
	return nil
}

// readUsers keeps remoteUser and containerUser when they are plain user
// names or ids: a feature installs for them.
func (d *Devcontainer) readUsers(top map[string]json.RawMessage) {
	var remote, container string
	_ = member(top, "remoteUser", &remote)
	_ = member(top, "containerUser", &container)
	if userRE.MatchString(remote) {
		d.RemoteUser = remote
	}
	if userRE.MatchString(container) {
		d.ContainerUser = container
	}
}

// member decodes top[key] into dst when present. A null member is absent.
func member(top map[string]json.RawMessage, key string, dst any) error {
	raw, ok := top[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s has the wrong type: %w", key, err)
	}
	return nil
}

// definitionPath is rel, relative to the definition's folder dir, as a path
// in the project. Absolute paths, variables and paths that leave the
// project are refused.
func definitionPath(dir, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	switch {
	case strings.Contains(rel, "${"):
		return "", fmt.Errorf("%q uses a variable, which Delta Agent does not substitute", rel)
	case path.IsAbs(rel) || filepath.IsAbs(rel):
		return "", fmt.Errorf("%q is an absolute path; Delta Agent builds only from inside the project", rel)
	case strings.ContainsAny(rel, "\x00\r\n"):
		return "", fmt.Errorf("%q is not a path", rel)
	}
	p := path.Clean(path.Join(dir, filepath.ToSlash(rel)))
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("%q leads out of the project folder, which Delta Agent does not build from", rel)
	}
	return p, nil
}

// readEnv collects containerEnv, then remoteEnv over it.
func (d *Devcontainer) readEnv(top map[string]json.RawMessage) error {
	var containerEnv map[string]string
	var remoteEnv map[string]*string
	if err := member(top, "containerEnv", &containerEnv); err != nil {
		return err
	}
	if err := member(top, "remoteEnv", &remoteEnv); err != nil {
		return err
	}
	vars := map[string]string{}
	for _, e := range d.composeEnv {
		vars[e.Name] = e.Value
	}
	var skipped []string
	add := func(k, v string) {
		if !envNameRE.MatchString(k) {
			skipped = append(skipped, k)
			return
		}
		value, ok := envValue(v)
		if !ok {
			// A remoteEnv value that cannot be written leaves the
			// containerEnv one in place.
			skipped = append(skipped, k)
			return
		}
		vars[k] = value
	}
	for k, v := range containerEnv {
		add(k, v)
	}
	for k, v := range remoteEnv {
		if v == nil {
			delete(vars, k)
			continue
		}
		add(k, *v)
	}
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		d.Env = append(d.Env, EnvVar{Name: k, Value: vars[k]})
	}
	if len(skipped) > 0 {
		sort.Strings(skipped)
		d.addNote(msgNoteOmittedEnv, i18n.Args{
			"syntax": "${containerEnv:NAME}",
			"names":  i18n.List(msgNoteList, dedupe(skipped)),
		})
	}
	return nil
}

// envValue is v as a double-quoted Dockerfile ENV value. ${containerEnv:NAME}
// becomes ${NAME}, the image's own variable; any other ${...} (localEnv,
// workspace folders) cannot be known when the image is built, and a line
// break cannot be written: both report false.
func envValue(v string) (string, bool) {
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", false
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch c {
		case '$':
			if strings.HasPrefix(v[i:], "${") {
				end := strings.IndexByte(v[i:], '}')
				if end < 0 {
					return "", false
				}
				name, ok := strings.CutPrefix(v[i+2:i+end], "containerEnv:")
				if !ok || !envNameRE.MatchString(name) {
					return "", false
				}
				b.WriteString("${" + name + "}")
				i += end
				continue
			}
			b.WriteString(`\$`)
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String(), true
}

// addIgnoredNotes notes the members Delta Agent reads but does not act on.
func (d *Devcontainer) addIgnoredNotes(top map[string]json.RawMessage) {
	if found := present(top, lifecycleCommands); len(found) > 0 {
		d.addNote(msgNoteLifecycle, i18n.Args{"commands": i18n.List(msgNoteList, found)})
	}
	if found := present(top, ignoredRunOptions); len(found) > 0 {
		d.addNote(msgNoteRunOptions, i18n.Args{"names": i18n.List(msgNoteList, found)})
	}
	if found := present(top, []string{"remoteUser", "containerUser"}); len(found) > 0 {
		d.addNote(msgNoteUsers, i18n.Args{"users": i18n.List(msgNoteOr, found)})
	}
	if raw, ok := top["build"]; ok {
		var b struct {
			Options []string `json:"options"`
		}
		if json.Unmarshal(raw, &b) == nil && len(b.Options) > 0 {
			d.addNote(msgNoteBuildOptions, nil)
		}
	}
}

// present lists the keys of top among names, in names' order.
func present(top map[string]json.RawMessage, names []string) []string {
	var out []string
	for _, k := range names {
		if _, ok := top[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func dedupe(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// StripJSONC turns JSON with comments (// and /* */), trailing commas and a
// byte order mark into plain JSON. Strings are left as they are.
func StripJSONC(b []byte) []byte {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	out := make([]byte, 0, len(b))
	inString := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inString {
			out = append(out, c)
			switch c {
			case '\\':
				if i+1 < len(b) {
					i++
					out = append(out, b[i])
				}
			case '"':
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			out = append(out, c)
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
			if i < len(b) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			end := bytes.Index(b[i+2:], []byte("*/"))
			if end < 0 {
				i = len(b)
				break
			}
			i += 2 + end + 1
			out = append(out, ' ')
		default:
			out = append(out, c)
		}
	}
	return dropTrailingCommas(out)
}

// dropTrailingCommas removes a comma that only whitespace separates from a
// closing bracket or brace.
func dropTrailingCommas(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inString := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inString {
			out = append(out, c)
			switch c {
			case '\\':
				if i+1 < len(b) {
					i++
					out = append(out, b[i])
				}
			case '"':
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
		}
		if c == ',' {
			j := i + 1
			for j < len(b) && (b[j] == ' ' || b[j] == '\t' || b[j] == '\n' || b[j] == '\r') {
				j++
			}
			if j < len(b) && (b[j] == '}' || b[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}
