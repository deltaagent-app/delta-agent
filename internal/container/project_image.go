package container

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
)

// A project's task containers run in one of four images:
//
//   - Delta Agent's built-in image (agent.Dockerfile), the default;
//   - the instance's [container] image, when the configuration names one;
//   - the repository's devcontainer image: devcontainer.json's image, the
//     image its Dockerfile builds, or its Docker Compose service's image or
//     build, with the definition's features installed (feature_stage.go)
//     and Delta Agent's agent layer on top;
//   - an image the project's settings name, with the agent layer on top.
//
// The agent layer copies Node and the agent CLIs out of the built-in image
// into /opt/delta-agent and puts small launchers for them first on PATH,
// so every image runs the same agent releases and the project's own
// toolchain (its node included) stays as the image has it. It adds git,
// bubblewrap and socat with the image's package manager when they are
// missing, and fails the build when the agents' Node cannot run there (musl
// images such as Alpine). The result is tagged delta-agent-project:<hash
// of the layer's Dockerfile>, so a changed definition builds a new image and
// an unchanged one is reused across projects, as the built-in image is. The
// image records which built-in image it took its agents from; when that one
// is rebuilt (`delta-agent container build --pull`), the layer is rebuilt at the
// next start.
//
// A devcontainer that builds from a Dockerfile is built from a private copy
// of its context (buildcontext.go): the files git does not ignore, copied
// through an os.Root, so neither the definition nor a symlink an agent
// planted can bring files from outside the project into an image. Its tag
// hashes that context too (contexthash.go), so a changed file the
// Dockerfile copies in builds a new image at the next start.

// Image sources a project chooses (model.Project.ContainerImageSource).
const (
	// SourceAuto uses the repository's devcontainer when it has one, else
	// the default image.
	SourceAuto = "auto"
	// SourceDefault always uses the default image.
	SourceDefault = "default"
	// SourceImage uses the image the project names, with the agents added.
	SourceImage = "image"
)

// Image kinds: where a plan's image comes from.
const (
	KindBuiltin      = "builtin"
	KindConfigured   = "configured"
	KindImage        = "image"
	KindDevcontainer = "devcontainer"
)

// Image states (ImageStatus).
const (
	StatusReady    = "ready"
	StatusMissing  = "missing"
	StatusOutdated = "outdated"
)

// ProjectImageRepo is the repository of the images Delta Agent makes for
// projects; base images a devcontainer's Dockerfile builds go to
// ProjectImageRepo-base.
const ProjectImageRepo = "delta-agent-project"

// LabelAgents is the label a project image carries: the id of the built-in
// image its agents came from.
const LabelAgents = "dev.platform.agents"

// imageRefRE is a conservative image reference: registry, path, tag and
// digest characters only, never an option or a second word.
var imageRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)

// ValidImageRef reports whether s is an image reference Delta Agent passes to
// the engine or writes into a Dockerfile.
func ValidImageRef(s string) bool { return len(s) <= 512 && imageRefRE.MatchString(s) }

// NormalizeSource is s as one of the Source values; "" is SourceAuto.
func NormalizeSource(s string) (string, bool) {
	switch v := strings.ToLower(strings.TrimSpace(s)); v {
	case "", SourceAuto:
		return SourceAuto, true
	case SourceDefault, SourceImage:
		return v, true
	default:
		return "", false
	}
}

// ImageRequest is what decides a project's image.
type ImageRequest struct {
	// Source and Image are the project's settings.
	Source string
	Image  string
	// ProjectDir is the project's working directory; empty for a task
	// without a project, which runs in the default image.
	ProjectDir string
	// DefaultImage is [container] image; empty means the built-in image.
	DefaultImage string
	// UID and GID are the operator's, which the agent runs as. With both
	// set (not root's), a layered image names the agent's user with the
	// groups of the user the image is made for (agent_users.go); zero
	// leaves the image's users as they are. AgentRoot is a rootless
	// Docker, whose agent is the container's root: the files the image's
	// user owned are chowned to 0 instead of UID.
	UID, GID  int
	AgentRoot bool
	// Home is the container home, the agent's $HOME, which that user's
	// entry names as its home directory too. Empty keeps the home the
	// image gives the uid. It is part of the image's tag.
	Home string
}

// ImagePlan is the image a project's task containers run in and how it is
// made.
type ImagePlan struct {
	// Image is what containers are started from.
	Image string
	// Kind is KindBuiltin, KindConfigured, KindImage or KindDevcontainer.
	Kind string
	// Base is the image the agents are added to (KindImage and
	// KindDevcontainer): the image named, or the tag a devcontainer's
	// Dockerfile build gets.
	Base string
	// Definition is the devcontainer.json the plan came from, relative to
	// the project; set too when the definition could not be used.
	Definition string
	// Dockerfile is the Dockerfile a devcontainer builds, relative to the
	// project.
	Dockerfile string
	// ComposeFiles and Service are set when the devcontainer's image is a
	// Docker Compose service's: the files, relative to the project, and the
	// service.
	ComposeFiles []string
	Service      string
	// Features are the features the devcontainer installs on its base, by
	// reference; FeaturesImage is the image they are installed in, which
	// the agents are added to.
	Features      []string
	FeaturesImage string
	// Notes say what of the definition is not used, or why it is not.
	Notes []string
	// NotesMsg words each note for the panel, aligned with Notes.
	NotesMsg []*i18n.Msg

	layer    string
	build    *baseBuild
	features *featureBuild
	users    *agentUsers
}

// Layered reports a plan that adds the agent layer to another image.
func (p ImagePlan) Layered() bool { return p.Kind == KindImage || p.Kind == KindDevcontainer }

// AgentGroups reports a plan whose image names the agent's user with the
// groups of the user the image is made for and chowns that user's files to
// the agent's uid (agent_users.go): its containers run as the bare uid
// (Spec.AgentGroups), so the engine gives the agent those groups.
func (p ImagePlan) AgentGroups() bool { return p.users != nil }

// LayerDockerfile is the agent layer's Dockerfile; empty unless Layered.
func (p ImagePlan) LayerDockerfile() string { return p.layer }

// baseBuild is a devcontainer's Dockerfile build.
type baseBuild struct {
	projectDir string
	dockerfile string
	context    string
	args       []string
	target     string
}

// DefaultPlan is the instance's default image: [container] image when set,
// else the built-in one.
func DefaultPlan(defaultImage string) ImagePlan {
	if defaultImage != "" {
		return ImagePlan{Image: defaultImage, Kind: KindConfigured}
	}
	return ImagePlan{Image: BuiltinImage(), Kind: KindBuiltin}
}

// ResolveImage decides a project's image from its settings and its
// repository. It reads the definition files and fingerprints a Dockerfile
// build's context; nothing is built or downloaded. An error is a definition
// or setting that cannot be used: the project's tasks must not start in
// another image instead.
func ResolveImage(ctx context.Context, req ImageRequest) (ImagePlan, error) {
	source, ok := NormalizeSource(req.Source)
	if !ok {
		return ImagePlan{}, fmt.Errorf("container image source %q must be auto, default or image", req.Source)
	}
	switch {
	case source == SourceImage:
		image := strings.TrimSpace(req.Image)
		if !ValidImageRef(image) {
			return ImagePlan{}, fmt.Errorf("the project's container image %q is not an image reference", image)
		}
		return layeredPlan(KindImage, image, image, nil, newAgentUsers(req.UID, req.GID, req.Home, "", "", req.AgentRoot)), nil
	case source == SourceDefault || req.ProjectDir == "":
		return DefaultPlan(req.DefaultImage), nil
	}
	root, err := os.OpenRoot(req.ProjectDir)
	if errors.Is(err, fs.ErrNotExist) {
		// The start fails on the missing workspace itself.
		return DefaultPlan(req.DefaultImage), nil
	}
	if err != nil {
		return ImagePlan{}, fmt.Errorf("read the project folder: %w", err)
	}
	defer root.Close()
	dc, err := FindDevcontainer(root)
	if errors.Is(err, errNoDevcontainer) {
		return DefaultPlan(req.DefaultImage), nil
	}
	if err != nil {
		return ImagePlan{}, fmt.Errorf("devcontainer: %w", err)
	}
	if dc.Unsupported != "" {
		plan := DefaultPlan(req.DefaultImage)
		plan.Definition = dc.Path
		note, msg := msgNoteNotUsed.Say(i18n.Args{"reason": dc.UnsupportedMsg})
		plan.Notes = []string{note}
		plan.NotesMsg = []*i18n.Msg{msg}
		return plan, nil
	}
	base := dc.Image
	var build *baseBuild
	if dc.Dockerfile != "" {
		dockerfile, err := root.ReadFile(filepath.FromSlash(dc.Dockerfile))
		if err != nil {
			return ImagePlan{}, fmt.Errorf("devcontainer: read %s: %w", dc.Dockerfile, err)
		}
		build = &baseBuild{
			projectDir: req.ProjectDir, dockerfile: dc.Dockerfile, context: dc.Context,
			args: dc.Args, target: dc.Target,
		}
		fingerprint, err := contextFingerprint(ctx, root, req.ProjectDir, dc.Context)
		if err != nil {
			return ImagePlan{}, fmt.Errorf("devcontainer: %w", err)
		}
		// The Dockerfile's own ignore file decides what the build sees.
		ignore, _ := root.ReadFile(filepath.FromSlash(dc.Dockerfile + ".dockerignore"))
		base = baseTag(build, dockerfile, ignore, fingerprint)
	}
	from := base
	var fb *featureBuild
	var refs []string
	if len(dc.Features) > 0 {
		fb = &featureBuild{
			projectDir: req.ProjectDir, definition: dc.Path, features: dc.Features,
			order: dc.FeatureOrder, lock: dc.lock, remoteUser: dc.RemoteUser, containerUser: dc.ContainerUser,
		}
		fb.image = featuresTag(base, fb)
		from = fb.image
		for _, f := range dc.Features {
			refs = append(refs, f.Ref)
		}
	}
	plan := layeredPlan(KindDevcontainer, base, from, dc.Env, newAgentUsers(req.UID, req.GID, req.Home, dc.RemoteUser, dc.ContainerUser, req.AgentRoot))
	plan.build, plan.features = build, fb
	plan.Dockerfile = dc.Dockerfile
	plan.ComposeFiles, plan.Service = dc.ComposeFiles, dc.Service
	plan.Features = refs
	if fb != nil {
		plan.FeaturesImage = fb.image
	}
	plan.Definition = dc.Path
	plan.Notes, plan.NotesMsg = dc.Notes, dc.NotesMsg
	return plan, nil
}

// layeredPlan adds the agent layer to from: base itself, or the image the
// definition's features are installed in on base.
func layeredPlan(kind, base, from string, env []EnvVar, users *agentUsers) ImagePlan {
	layer := agentLayer(from, env, users)
	return ImagePlan{Image: ProjectImageRepo + ":" + shortHash(layer), Kind: kind, Base: base, layer: layer, users: users}
}

// baseTag names a devcontainer's Dockerfile build by what it builds from:
// the Dockerfile and its ignore file, its place, the context's place and
// fingerprint, the arguments and the target.
func baseTag(b *baseBuild, dockerfile, ignore []byte, fingerprint string) string {
	h := sha256.New()
	fmt.Fprintf(h, "dockerfile %s\ncontext %s %s\ntarget %s\n", b.dockerfile, b.context, fingerprint, b.target)
	for _, a := range b.args {
		fmt.Fprintf(h, "arg %s\n", a)
	}
	h.Write([]byte("\n"))
	h.Write(dockerfile)
	if len(ignore) > 0 {
		h.Write([]byte("\nignore\n"))
		h.Write(ignore)
	}
	return ProjectImageRepo + "-base:" + hex.EncodeToString(h.Sum(nil))[:12]
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

// agentChownJS is the Node program the layer runs in the project image to
// chown the files the image's old user uid owned to the agent's uid in the
// container. It reads and removes the uid the users stage wrote, skips the
// walk when there is none or it is already the agent's, never follows a
// symlink and stays on the root filesystem (like find -xdev), and skips the
// kernel's pseudo filesystems. It runs from Delta Agent's built-in image with
// no tool of the project image.
const agentChownJS = `const fs=require("fs");` +
	`const file=process.argv[1],owner=Number(process.argv[2]);` +
	`let raw="";try{raw=fs.readFileSync(file,"utf8");}catch(e){if(e.code!=="ENOENT")throw e;}` +
	`try{fs.unlinkSync(file);}catch(e){if(e.code!=="ENOENT")throw e;}` +
	`const old=Number(raw.trim()||"0");` +
	`if(!(old>0)||old===owner)process.exit(0);` +
	`const rootDev=fs.lstatSync("/").dev;` +
	`function walk(p){const st=fs.lstatSync(p);` +
	`if(st.uid===old)fs.lchownSync(p,owner,st.gid);` +
	`if(st.isDirectory()&&st.dev===rootDev){` +
	`for(const n of fs.readdirSync(p)){` +
	`if(p==="/"&&(n==="proc"||n==="sys"||n==="dev"))continue;` +
	`walk(p==="/"?"/"+n:p+"/"+n);}}}` +
	`walk("/");`

// agentLayer is the Dockerfile that adds the agents to base. The first
// stage writes the launchers inside the built-in image, where the CLIs'
// own links can be read: a Node script gets a launcher that runs it with
// the copied Node, never the image's own; a native binary is copied into
// /opt/delta-agent/bin and linked. With users, a stage in the built-in
// image rewrites the image's passwd and group files (agent_users.go), which
// the last stage copies in.
func agentLayer(base string, env []EnvVar, users *agentUsers) string {
	project := ""
	if users != nil {
		project = " AS platform-project"
	}
	var b strings.Builder
	b.WriteString(`# Delta Agent's agent layer: the agent CLIs from Delta Agent's built-in image, added
# to a project's image. Generated, and tagged by the hash of this text.
FROM ` + BuiltinImage() + ` AS delta-agents
RUN set -e; mkdir -p /opt/delta-agent/shims /opt/delta-agent/bin; \
    for b in claude codex opencode agy; do \
      t=$(readlink -f "/usr/local/bin/$b") || continue; [ -f "$t" ] || continue; \
      case "$t" in \
        /usr/local/lib/node_modules/*) \
          dest="/opt/delta-agent/lib/node_modules/${t#/usr/local/lib/node_modules/}"; \
          if [ "$(head -c 2 "$t")" = '#!' ] && head -n 1 "$t" | grep -q node; then \
            printf '#!/bin/sh\nexec /opt/delta-agent/bin/node %s "$@"\n' "$dest" > "/opt/delta-agent/shims/$b"; \
            chmod 755 "/opt/delta-agent/shims/$b"; \
          else ln -s "$dest" "/opt/delta-agent/shims/$b"; fi ;; \
        *) \
          dest="/opt/delta-agent/bin/$b"; \
          cp "$t" "$dest"; chmod 755 "$dest"; \
          ln -s "$dest" "/opt/delta-agent/shims/$b" ;; \
      esac; \
    done

FROM ` + base + project + `
USER root
COPY --from=delta-agents /opt/delta-agent/bin /opt/delta-agent/bin
COPY --from=delta-agents /usr/local/bin/node /opt/delta-agent/bin/node
COPY --from=delta-agents /usr/local/lib/node_modules /opt/delta-agent/lib/node_modules
COPY --from=delta-agents /opt/delta-agent/shims /opt/delta-agent/shims
# git for the agents' work; bubblewrap and socat for the CLIs' own command
# sandbox. Added only when missing, with whichever package manager the image has.
RUN set -e; missing=; \
    for c in git bwrap socat; do command -v "$c" >/dev/null 2>&1 || missing="$missing $c"; done; \
    if [ -n "$missing" ]; then \
      echo "delta-agent: adding$missing"; \
      if command -v apt-get >/dev/null 2>&1; then \
        export DEBIAN_FRONTEND=noninteractive; apt-get update; \
        apt-get install -y --no-install-recommends git bubblewrap socat ca-certificates procps; \
        rm -rf /var/lib/apt/lists/*; \
      elif command -v dnf >/dev/null 2>&1; then dnf install -y git bubblewrap socat ca-certificates procps-ng; dnf clean all; \
      elif command -v microdnf >/dev/null 2>&1; then microdnf install -y git bubblewrap socat ca-certificates procps-ng; microdnf clean all; \
      elif command -v yum >/dev/null 2>&1; then yum install -y git bubblewrap socat ca-certificates procps-ng; yum clean all; \
      elif command -v zypper >/dev/null 2>&1; then zypper --non-interactive install git bubblewrap socat ca-certificates procps; \
      else echo "delta-agent: no package manager found; the image lacks$missing" >&2; fi; \
    fi; \
    /opt/delta-agent/bin/node --version >/dev/null || { \
      echo "delta-agent: the agents' Node.js cannot run in this image; it needs glibc (Alpine and other musl images are not supported)" >&2; \
      exit 1; }
`)
	if users != nil {
		b.WriteString(users.usersStage("platform-project"))
		b.WriteString("\nFROM platform-project\n")
		// The user the image is made for may have another uid: the users
		// stage renumbered its entry to the operator's uid and wrote the
		// old uid beside the files. Chown what it owned before the
		// rewritten files are copied in last, so a folder only that uid
		// could write is the agent's, as updateRemoteUserUID does. The
		// built-in image's own Node walks the image (never a find or
		// chown of the project's, nor any tool after the users copy).
		b.WriteString("COPY --from=" + usersStageName + " " + usersDir + "/out/renumber /opt/delta-agent/renumber\n")
		b.WriteString("RUN /opt/delta-agent/bin/node -e " + shellQuote(agentChownJS) +
			" /opt/delta-agent/renumber " + strconv.Itoa(users.owner) + "\n")
		b.WriteString("COPY --from=" + usersStageName + " " + usersDir + "/out/passwd " + usersDir + "/out/group /etc/\n")
	}
	for _, e := range env {
		b.WriteString("ENV " + e.Name + "=" + e.Value + "\n")
	}
	b.WriteString(`ENV PATH="/opt/delta-agent/shims:${PATH}" DISABLE_AUTOUPDATER=1
ENTRYPOINT []
CMD []
`)
	return b.String()
}

// ImageStatus reports whether plan's image is ready, missing (built or
// pulled when it is next needed) or outdated: a project image whose agents
// came from a built-in image that has since been rebuilt.
func ImageStatus(ctx context.Context, r Runtime, plan ImagePlan) (string, error) {
	ok, err := ImageExists(ctx, r, plan.Image)
	if err != nil {
		return "", err
	}
	if !ok {
		return StatusMissing, nil
	}
	if !plan.Layered() {
		return StatusReady, nil
	}
	agents, err := ImageID(ctx, r, BuiltinImage())
	if err != nil || agents == "" {
		// Without the built-in image there is nothing newer to take.
		return StatusReady, nil
	}
	label, err := imageLabel(ctx, r, plan.Image, LabelAgents)
	if err != nil {
		return "", err
	}
	if label != agents {
		return StatusOutdated, nil
	}
	return StatusReady, nil
}

// BuildOptions are how EnsureImage builds.
type BuildOptions struct {
	// Pull fetches newer base images and builds without the cache: the
	// built-in image with the agents' newest releases, a project's base
	// with its newest one. Without it only what is missing or outdated is
	// made.
	Pull bool
	// Force builds a project image's base, features and layer again even
	// when they are ready (the engine's cache still applies), and
	// downloads the features again.
	Force bool
	// Out receives the engine's output.
	Out io.Writer
	// ScratchDir is a private folder for build context copies.
	ScratchDir string
	// Protected are paths no build context may contain: the server's data
	// directory, database and secrets key.
	Protected []string
	// Logins finds the registry login a private feature is downloaded
	// and a base image pulled with (image_pull.go). A feature's download
	// is the server's own, so the login never reaches the engine; a pull
	// hands it to the engine for that pull only, never in its arguments.
	// Neither puts it in the build context or the image. Nil asks every
	// registry anonymously for features and leaves pulls to the engine's
	// own login.
	Logins RegistryLogins
}

// EnsureImage makes plan's image available: the built-in image is built, a
// configured one pulled, and a project image built on the built-in one
// (built first when missing) and its base (pulled, or built from the
// devcontainer's Dockerfile), with the definition's features installed in
// between. Every pull uses the stored login for its registry when there is
// one (Pull).
func EnsureImage(ctx context.Context, r Runtime, plan ImagePlan, opts BuildOptions) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	opts.Out = out
	switch plan.Kind {
	case KindBuiltin, KindConfigured:
		if !opts.Pull {
			ok, err := ImageExists(ctx, r, plan.Image)
			if err != nil {
				return fmt.Errorf("inspect image %s: %w", plan.Image, err)
			}
			if ok {
				return nil
			}
		}
		if plan.Kind == KindBuiltin {
			return BuildBuiltin(ctx, r, opts.Pull, out)
		}
		return Pull(ctx, r, plan.Image, opts)
	case KindImage, KindDevcontainer:
	default:
		return fmt.Errorf("unknown image kind %q", plan.Kind)
	}
	if plan.layer == "" {
		return errors.New("the project image has no agent layer")
	}
	if !opts.Pull && !opts.Force {
		status, err := ImageStatus(ctx, r, plan)
		if err != nil {
			return fmt.Errorf("inspect image %s: %w", plan.Image, err)
		}
		if status == StatusReady {
			return nil
		}
	}
	ok, err := ImageExists(ctx, r, BuiltinImage())
	if err != nil {
		return fmt.Errorf("inspect image %s: %w", BuiltinImage(), err)
	}
	if !ok {
		fmt.Fprintf(out, "== building Delta Agent's agent image %s, which the agents are copied from\n", BuiltinImage())
		if err := BuildBuiltin(ctx, r, false, out); err != nil {
			return err
		}
	}
	agents, err := ImageID(ctx, r, BuiltinImage())
	if err != nil {
		return fmt.Errorf("inspect image %s: %w", BuiltinImage(), err)
	}
	switch {
	case plan.build != nil:
		ok, err := ImageExists(ctx, r, plan.Base)
		if err != nil {
			return fmt.Errorf("inspect image %s: %w", plan.Base, err)
		}
		if opts.Pull || opts.Force || !ok {
			if err := buildBase(ctx, r, plan, opts, out); err != nil {
				return err
			}
		}
	default:
		// Pulled here, not by the layer's own FROM, so that the pull
		// uses the registry's stored login.
		ok := false
		if !opts.Pull {
			if ok, err = ImageExists(ctx, r, plan.Base); err != nil {
				return fmt.Errorf("inspect image %s: %w", plan.Base, err)
			}
		}
		if !ok {
			if err := Pull(ctx, r, plan.Base, opts); err != nil {
				return err
			}
		}
	}
	from := plan.Base
	if fb := plan.features; fb != nil {
		ok, err := ImageExists(ctx, r, fb.image)
		if err != nil {
			return fmt.Errorf("inspect image %s: %w", fb.image, err)
		}
		if opts.Pull || opts.Force || !ok {
			if err := buildFeatures(ctx, r, plan, opts, out); err != nil {
				return err
			}
		}
		from = fb.image
	}
	args := []string{"build", "-t", plan.Image, "--label", LabelAgents + "=" + agents}
	if u := plan.users; u != nil {
		// The user the image is made for, as its features installed for
		// it: the definition's, else the base image's, which is here by
		// now (built or pulled above).
		_, remote := imageUsers(ctx, r, plan.Base, u.containerUser, u.remoteUser)
		fmt.Fprintf(out, "== the agent's user (uid %d) takes the groups of %s, the user the image is made for\n", u.uid, remote)
		args = append(args, "--build-arg", RemoteUserArg+"="+remote)
	}
	fmt.Fprintf(out, "== adding the agents to %s as %s\n", from, plan.Image)
	cmd := exec.CommandContext(ctx, r.Binary, append(args, "-")...)
	cmd.Stdin = strings.NewReader(plan.layer)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("add the agents to %s: %w", from, err)
	}
	return nil
}

// buildBase builds a devcontainer's Dockerfile from a private copy of its
// context. The images its FROMs name whose registry has a stored login are
// pulled first, with it (pullBuildBases).
func buildBase(ctx context.Context, r Runtime, plan ImagePlan, opts BuildOptions, out io.Writer) error {
	b := plan.build
	if opts.ScratchDir == "" {
		return errors.New("no folder to copy the build context into")
	}
	if err := os.MkdirAll(opts.ScratchDir, 0o700); err != nil {
		return err
	}
	dst, err := os.MkdirTemp(opts.ScratchDir, "context-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dst)
	fmt.Fprintf(out, "== copying the build context %s of %s\n", b.context, plan.Definition)
	n, size, err := snapshotContext(ctx, b, dst, opts.Protected)
	if err != nil {
		return fmt.Errorf("copy the build context: %w", err)
	}
	fmt.Fprintf(out, "   %d files, %d bytes\n", n, size)
	dockerfile := filepath.Join(dst, filepath.FromSlash(b.dockerfile))
	// Read inside the copy only: a Dockerfile that links out of it names
	// no bases here, and the build decides what it is.
	var refs []string
	if root, err := os.OpenRoot(dst); err == nil {
		if src, err := root.ReadFile(filepath.FromSlash(b.dockerfile)); err == nil {
			refs = dockerfileImages(src, b.args)
		}
		root.Close()
	}
	opts.Out = out
	bases, pulled, err := pullBuildBases(ctx, r, refs, opts)
	if err != nil {
		return err
	}
	args := []string{"build", "-t", plan.Base, "-f", dockerfile}
	for _, a := range b.args {
		args = append(args, "--build-arg", a)
	}
	if b.target != "" {
		args = append(args, "--target", b.target)
	}
	switch {
	case opts.Pull && pulled:
		// Its bases were pulled just now; --pull would ask their
		// registries again without the stored login.
		args = append(args, "--no-cache")
	case opts.Pull:
		args = append(args, "--pull", "--no-cache")
	}
	args = append(args, filepath.Join(dst, filepath.FromSlash(b.context)))
	fmt.Fprintf(out, "== building %s from %s\n", plan.Base, b.dockerfile)
	var tail tailBuffer
	w := io.MultiWriter(out, &tail)
	cmd := exec.CommandContext(ctx, r.Binary, args...)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		err = fmt.Errorf("build %s from %s: %w", plan.Base, b.dockerfile, err)
		if registryRefused(tail.String()) {
			err = fmt.Errorf("%w; %s", err, bases.refusal(r, tail.String()))
		}
		return err
	}
	return nil
}

// ImageID is image's id, or "" when it is not here.
func ImageID(ctx context.Context, r Runtime, image string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// imageLabel is one label of image; "" when it has none.
func imageLabel(ctx context.Context, r Runtime, image, label string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, r.Binary, "image", "inspect", "--format", `{{index .Config.Labels "`+label+`"}}`, image)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(out))
	if v == "<no value>" {
		v = ""
	}
	return v, nil
}
