package container

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"deltaagent.app/delta-agent/internal/i18n"
)

// A devcontainer.json can name a Docker Compose service instead of an image
// (dockerComposeFile, service). Delta Agent makes the task image from that one
// service: its image, or the Dockerfile its build names, with the build's
// context, arguments and target. Nothing else of the compose files is used:
// not the other services, and none of the service's run options (ports,
// volumes, networks, privileges, command), because Delta Agent starts task
// containers its own way.
//
// The files are read, never run through `docker compose`: a compose file
// interpolates the host's environment and can include files from anywhere,
// and a definition an agent can edit must get neither. A variable with a
// default (${NAME:-value}) takes that default, as if nothing were set; a
// value that needs a variable Delta Agent cannot know is left out, or makes
// the definition fail where it decides the image.

// maxComposeFiles caps dockerComposeFile; real definitions list one to three.
const maxComposeFiles = 16

// composeService is one service, merged across the compose files in order
// (a later file overrides an earlier one, key by key).
type composeService struct {
	image      *string
	hasBuild   bool
	context    *string
	dockerfile *string
	target     *string
	inline     bool
	args       map[string]*string
	buildOther map[string]bool
	env        map[string]*string
	other      map[string]bool
	extends    bool
}

// readCompose fills d from the compose service its definition names. dir is
// the definition's folder; files and service come from dockerComposeFile
// and service.
func (d *Devcontainer) readCompose(top map[string]json.RawMessage, root *os.Root) error {
	var files []string
	raw := top["dockerComposeFile"]
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		files = []string{one}
	} else if err := json.Unmarshal(raw, &files); err != nil {
		return errors.New("dockerComposeFile must be a path or a list of paths")
	}
	var service string
	if err := member(top, "service", &service); err != nil {
		return err
	}
	service = strings.TrimSpace(service)
	switch {
	case len(files) == 0:
		return errors.New("dockerComposeFile names no file")
	case len(files) > maxComposeFiles:
		return fmt.Errorf("dockerComposeFile names %d files, more than the %d Delta Agent reads", len(files), maxComposeFiles)
	case service == "":
		return errors.New("a definition with dockerComposeFile must name its service")
	case root == nil:
		return errors.New("the compose files cannot be read")
	}
	dir := path.Dir(d.Path)
	var paths []string
	for _, f := range files {
		p, err := definitionPath(dir, f)
		if err != nil {
			return fmt.Errorf("dockerComposeFile %w", err)
		}
		paths = append(paths, p)
	}
	d.ComposeFiles, d.Service = paths, service

	svc := &composeService{args: map[string]*string{}, env: map[string]*string{}, other: map[string]bool{}, buildOther: map[string]bool{}}
	found := false
	others := map[string]bool{}
	for _, p := range paths {
		raw, err := readDefinition(root, p)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("its compose file %s is not in the project", p)
		}
		if err != nil {
			return err
		}
		services, err := composeServices(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		for name, node := range services {
			if name != service {
				others[name] = true
				continue
			}
			found = true
			if err := svc.merge(node); err != nil {
				return fmt.Errorf("%s: service %s: %w", p, service, err)
			}
		}
	}
	if !found {
		return fmt.Errorf("service %q is not in %s", service, strings.Join(paths, ", "))
	}
	if svc.extends {
		d.setUnsupported(msgUnsupportedComposeExtends, i18n.Args{"service": service})
		return nil
	}
	// Paths in every compose file are relative to the first file's folder,
	// as Compose reads them.
	base := path.Dir(paths[0])
	var skipped []string
	switch {
	case svc.hasBuild:
		if svc.inline {
			d.setUnsupported(msgUnsupportedComposeInline, i18n.Args{"service": service})
			return nil
		}
		ctxDir := "."
		if svc.context != nil {
			v, ok := interpolate(*svc.context)
			if !ok {
				return fmt.Errorf("service %s: build.context %q uses a variable Delta Agent cannot know", service, *svc.context)
			}
			if strings.TrimSpace(v) != "" {
				ctxDir = v
			}
		}
		if remoteContext(ctxDir) {
			d.setUnsupported(msgUnsupportedComposeRemote, i18n.Args{"service": service, "context": ctxDir})
			return nil
		}
		cx, err := definitionPath(base, ctxDir)
		if err != nil {
			return fmt.Errorf("service %s: build.context %w", service, err)
		}
		dockerfile := "Dockerfile"
		if svc.dockerfile != nil {
			v, ok := interpolate(*svc.dockerfile)
			if !ok {
				return fmt.Errorf("service %s: build.dockerfile %q uses a variable Delta Agent cannot know", service, *svc.dockerfile)
			}
			if strings.TrimSpace(v) != "" {
				dockerfile = v
			}
		}
		df, err := definitionPath(cx, dockerfile)
		if err != nil {
			return fmt.Errorf("service %s: build.dockerfile %w", service, err)
		}
		if info, err := root.Stat(filepath.FromSlash(df)); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("service %s: its Dockerfile %s is not a file in the project", service, df)
		}
		if info, err := root.Stat(filepath.FromSlash(cx)); err != nil || !info.IsDir() {
			return fmt.Errorf("service %s: its build context %s is not a folder in the project", service, cx)
		}
		d.Dockerfile, d.Context = df, cx
		if svc.target != nil {
			t, ok := interpolate(*svc.target)
			t = strings.TrimSpace(t)
			if !ok || (t != "" && !targetRE.MatchString(t)) {
				return fmt.Errorf("service %s: build.target %q is not a stage name", service, *svc.target)
			}
			d.Target = t
		}
		for _, k := range sortedKeys(svc.args) {
			v := svc.args[k]
			if !envNameRE.MatchString(k) {
				return fmt.Errorf("service %s: build argument %q is not a valid name", service, k)
			}
			if v == nil {
				skipped = append(skipped, k)
				continue
			}
			value, ok := interpolate(*v)
			if !ok || strings.ContainsAny(value, "\r\n\x00") {
				skipped = append(skipped, k)
				continue
			}
			d.Args = append(d.Args, k+"="+value)
		}
		sort.Strings(d.Args)
		if len(skipped) > 0 {
			d.addNote(msgNoteComposeBuildArgs, i18n.Args{
				"service": service,
				"names":   i18n.List(msgNoteList, skipped),
			})
		}
		if len(svc.buildOther) > 0 {
			d.addNote(msgNoteComposeBuildOptions, i18n.Args{
				"service": service,
				"names":   i18n.List(msgNoteList, sortedKeys(svc.buildOther)),
			})
		}
	case svc.image != nil:
		image, ok := interpolate(*svc.image)
		image = strings.TrimSpace(image)
		if !ok || !ValidImageRef(image) {
			return fmt.Errorf("service %s: image %q is not an image reference Delta Agent can use", service, *svc.image)
		}
		d.Image = image
	default:
		return fmt.Errorf("service %s names neither an image nor a build", service)
	}
	// The service's environment is part of the development environment,
	// as containerEnv is; the definition's own variables override it.
	var envSkipped []string
	for _, k := range sortedKeys(svc.env) {
		v := svc.env[k]
		if v == nil {
			envSkipped = append(envSkipped, k)
			continue
		}
		value, ok := interpolate(*v)
		if !ok || !envNameRE.MatchString(k) {
			envSkipped = append(envSkipped, k)
			continue
		}
		quoted, ok := envValue(value)
		if !ok {
			envSkipped = append(envSkipped, k)
			continue
		}
		d.composeEnv = append(d.composeEnv, EnvVar{Name: k, Value: quoted})
	}
	if len(envSkipped) > 0 {
		d.addNote(msgNoteComposeEnv, i18n.Args{
			"service": service,
			"names":   i18n.List(msgNoteList, envSkipped),
		})
	}
	if len(svc.other) > 0 {
		d.addNote(msgNoteComposeRunOptions, i18n.Args{
			"service": service,
			"names":   i18n.List(msgNoteList, sortedKeys(svc.other)),
		})
	}
	if len(others) > 0 {
		d.addNote(msgNoteComposeOtherServices, i18n.Args{
			"names": i18n.List(msgNoteList, sortedKeys(others)),
		})
	}
	return nil
}

// remoteContext reports a build context Compose fetches: a git URL or an
// archive on the web.
func remoteContext(c string) bool {
	c = strings.TrimSpace(c)
	return strings.Contains(c, "://") || strings.HasPrefix(c, "git@") || strings.HasSuffix(c, ".git")
}

// composeServices parses a compose file and returns its services.
func composeServices(raw []byte) (map[string]*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	if doc.Kind == 0 {
		return nil, nil
	}
	top, err := yamlMapping(&doc)
	if err != nil {
		return nil, err
	}
	node, ok := top["services"]
	if !ok {
		return nil, nil
	}
	services, err := yamlMapping(node)
	if err != nil {
		return nil, fmt.Errorf("services: %w", err)
	}
	return services, nil
}

// yamlDepth bounds alias and merge-key chains.
const yamlDepth = 32

// yamlMapping is a mapping node's entries, its aliases followed and its
// merge keys (<<) applied, the mapping's own keys winning. A null node is
// an empty mapping.
func yamlMapping(n *yaml.Node) (map[string]*yaml.Node, error) {
	return yamlMappingDepth(n, 0)
}

func yamlMappingDepth(n *yaml.Node, depth int) (map[string]*yaml.Node, error) {
	n, err := yamlResolve(n, depth)
	if err != nil {
		return nil, err
	}
	out := map[string]*yaml.Node{}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return out, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("is not a mapping")
	}
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
			v, err := yamlResolve(v, depth)
			if err != nil {
				return nil, err
			}
			if v.Kind == yaml.SequenceNode {
				merges = append(merges, v.Content...)
			} else {
				merges = append(merges, v)
			}
			continue
		}
		if k.Kind != yaml.ScalarNode {
			return nil, errors.New("has a key that is not a scalar")
		}
		out[k.Value] = v
	}
	// In a list of merged mappings, the first wins.
	for i := len(merges) - 1; i >= 0; i-- {
		m, err := yamlMappingDepth(merges[i], depth+1)
		if err != nil {
			return nil, fmt.Errorf("merge key: %w", err)
		}
		for k, v := range m {
			if _, own := ownKey(n, k); !own {
				out[k] = v
			}
		}
	}
	return out, nil
}

// ownKey reports whether mapping n writes key itself.
func ownKey(n *yaml.Node, key string) (*yaml.Node, bool) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Tag != "!!merge" && k.Value == key {
			return n.Content[i+1], true
		}
	}
	return nil, false
}

// yamlResolve follows aliases and unwraps a document node.
func yamlResolve(n *yaml.Node, depth int) (*yaml.Node, error) {
	for n != nil && (n.Kind == yaml.AliasNode || n.Kind == yaml.DocumentNode) {
		if depth++; depth > yamlDepth {
			return nil, errors.New("nests aliases too deeply")
		}
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		} else if len(n.Content) == 1 {
			n = n.Content[0]
		} else {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, nil
		}
	}
	if n == nil {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, nil
	}
	return n, nil
}

// yamlScalar is a scalar's text as written ("1.20" stays "1.20"); a null
// is nil.
func yamlScalar(n *yaml.Node) (*string, error) {
	n, err := yamlResolve(n, 0)
	if err != nil {
		return nil, err
	}
	if n.Kind != yaml.ScalarNode {
		return nil, errors.New("is not a single value")
	}
	if n.Tag == "!!null" {
		return nil, nil
	}
	v := n.Value
	return &v, nil
}

// yamlStringMap reads Compose's "mapping or list" form (args,
// environment): {NAME: value} or [NAME=value, NAME]. A name without a value
// takes it from the environment: nil.
func yamlStringMap(n *yaml.Node, into map[string]*string) error {
	n, err := yamlResolve(n, 0)
	if err != nil {
		return err
	}
	if n.Kind == yaml.SequenceNode {
		for _, item := range n.Content {
			s, err := yamlScalar(item)
			if err != nil || s == nil {
				return errors.New("has an entry that is not NAME=value")
			}
			if name, value, ok := strings.Cut(*s, "="); ok {
				into[name] = &value
			} else {
				into[*s] = nil
			}
		}
		return nil
	}
	m, err := yamlMapping(n)
	if err != nil {
		return err
	}
	for k, v := range m {
		s, err := yamlScalar(v)
		if err != nil {
			return fmt.Errorf("%s %w", k, err)
		}
		into[k] = s
	}
	return nil
}

// merge applies one file's definition of the service.
func (s *composeService) merge(node *yaml.Node) error {
	m, err := yamlMapping(node)
	if err != nil {
		return err
	}
	for key, v := range m {
		switch key {
		case "image":
			if s.image, err = yamlScalar(v); err != nil {
				return fmt.Errorf("image %w", err)
			}
		case "build":
			if err := s.mergeBuild(v); err != nil {
				return fmt.Errorf("build %w", err)
			}
		case "environment":
			if err := yamlStringMap(v, s.env); err != nil {
				return fmt.Errorf("environment %w", err)
			}
		case "extends":
			s.extends = true
		default:
			s.other[key] = true
		}
	}
	return nil
}

// mergeBuild applies a build: a context path, or a mapping.
func (s *composeService) mergeBuild(n *yaml.Node) error {
	r, err := yamlResolve(n, 0)
	if err != nil {
		return err
	}
	s.hasBuild = true
	if r.Kind == yaml.ScalarNode {
		if s.context, err = yamlScalar(r); err != nil {
			return err
		}
		return nil
	}
	m, err := yamlMapping(r)
	if err != nil {
		return err
	}
	for key, v := range m {
		switch key {
		case "context":
			s.context, err = yamlScalar(v)
		case "dockerfile":
			s.dockerfile, err = yamlScalar(v)
		case "target":
			s.target, err = yamlScalar(v)
		case "args":
			err = yamlStringMap(v, s.args)
		case "dockerfile_inline":
			s.inline = true
		default:
			s.buildOther[key] = true
		}
		if err != nil {
			return fmt.Errorf("%s %w", key, err)
		}
	}
	return nil
}

// interpolate resolves Compose's variable syntax as if no variable were
// set: $$ is a dollar sign, ${NAME:-default} and ${NAME-default} take the
// default, ${NAME:+alt} is empty. A variable without a default (${NAME},
// $NAME, ${NAME:?message}) cannot be known: ok is false.
func interpolate(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '$' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		switch next := s[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i++
		case next == '{':
			end := matchingBrace(s, i+1)
			if end < 0 {
				return "", false
			}
			expr := s[i+2 : end]
			value, ok := interpolateExpr(expr)
			if !ok {
				return "", false
			}
			b.WriteString(value)
			i = end
		case next == '_' || (next >= 'A' && next <= 'Z') || (next >= 'a' && next <= 'z'):
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// interpolateExpr is the value of ${expr} with no variable set.
func interpolateExpr(expr string) (string, bool) {
	j := 0
	for j < len(expr) && (expr[j] == '_' || (expr[j] >= '0' && expr[j] <= '9') ||
		(expr[j] >= 'A' && expr[j] <= 'Z') || (expr[j] >= 'a' && expr[j] <= 'z')) {
		j++
	}
	if !envNameRE.MatchString(expr[:j]) {
		return "", false
	}
	switch rest := expr[j:]; {
	case strings.HasPrefix(rest, ":-"):
		return interpolate(rest[2:])
	case strings.HasPrefix(rest, "-"):
		return interpolate(rest[1:])
	case strings.HasPrefix(rest, ":+"), strings.HasPrefix(rest, "+"):
		return "", true
	default:
		// ${NAME}, ${NAME:?message}, ${NAME?message}.
		return "", false
	}
}

// matchingBrace is the index of the } that closes the { at open.
func matchingBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// sortedKeys is m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
