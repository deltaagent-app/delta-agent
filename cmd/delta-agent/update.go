package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/updates"
)

const installStampName = ".delta-agent.sha256"

var errUpdateOffline = errors.New("offline mode is on; no request was made. An admin can turn it off in Settings › Server, or set [network] offline = false")

// updateOptions are the flags of `delta-agent update`.
type updateOptions struct {
	check    bool
	version  string
	from     string
	manifest string
	config   string
	dir      string
}

// updateDeps are the process seams of updateCommand, replaced in tests.
type updateDeps struct {
	in      io.Reader
	out     io.Writer
	errOut  io.Writer
	version string
	// exePath overrides os.Executable in tests.
	exePath    string
	buildInfo  func() (*debug.BuildInfo, bool)
	hashFile   func(string) (string, error)
	runInstall func(ctx context.Context, installer string, args []string, in io.Reader, out, errOut io.Writer) error
	// releaseManifest describes a version named with --version when no stable
	// release is published yet.
	releaseManifest func(manifestURL, version string) (updates.Manifest, bool)
}

func defaultUpdateDeps() updateDeps {
	return updateDeps{
		in:         os.Stdin,
		out:        os.Stdout,
		errOut:     os.Stderr,
		version:    version,
		buildInfo:  debug.ReadBuildInfo,
		hashFile:   sha256File,
		runInstall: runUpdateInstaller,
	}
}

func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	opts := updateOptions{}
	fs.BoolVar(&opts.check, "check", false, "only check whether a newer release is available")
	fs.StringVar(&opts.version, "version", "", "install this version (default: the newest release)")
	fs.StringVar(&opts.from, "from", "", "folder or URL holding one release's files (passed to install.sh)")
	fs.StringVar(&opts.manifest, "manifest", "", "release manifest URL or local file (default: [updates] url)")
	fs.StringVar(&opts.config, "config", "", "configuration file")
	fs.StringVar(&opts.dir, "dir", "", "directory to install into (default: the binary's directory)")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: delta-agent update [--check] [--version X.Y.Z] [--from SOURCE] [--manifest URL|PATH] [--dir PATH]\n\n"+
			"Upgrade a delta-agent installed by scripts/install.sh in one step. Other installs\n"+
			"print the command to run instead. --check reports whether a newer release exists\n"+
			"without installing it. Offline mode refuses every network request.\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
	if err := updateCommand(context.Background(), opts, defaultUpdateDeps()); err != nil {
		fmt.Fprintf(os.Stderr, "update: %v\n", err)
		os.Exit(1)
	}
}

func updateCommand(ctx context.Context, opts updateOptions, d updateDeps) error {
	if d.in == nil {
		d.in = os.Stdin
	}
	if d.out == nil {
		d.out = os.Stdout
	}
	if d.errOut == nil {
		d.errOut = os.Stderr
	}
	if d.buildInfo == nil {
		d.buildInfo = debug.ReadBuildInfo
	}
	if d.hashFile == nil {
		d.hashFile = sha256File
	}
	if d.runInstall == nil {
		d.runInstall = runUpdateInstaller
	}
	if d.releaseManifest == nil {
		d.releaseManifest = updates.ReleaseManifest
	}
	if strings.TrimSpace(d.version) == "" {
		d.version = version
	}

	fileCfg, err := config.LoadReadOnly(opts.config)
	if err != nil {
		return err
	}
	// Honor offline and [updates] url stored from Settings as well as the
	// file, when the database is readable.
	cfg, _, _ := effectiveConfig(ctx, fileCfg)
	offline := cfg.Network.Offline

	if offline && isHTTPURL(strings.TrimSpace(opts.from)) {
		return errUpdateOffline
	}
	source := strings.TrimSpace(opts.manifest)
	if source == "" {
		source = strings.TrimSpace(cfg.Updates.URL)
	}
	if source == "" {
		return errors.New("no release manifest URL: pass --manifest <url|path>, or set [updates] url in config.toml")
	}
	target := strings.TrimPrefix(strings.TrimSpace(opts.version), "v")
	manifest, err := fetchUpdateManifest(ctx, source, offline)
	if errors.Is(err, updates.ErrNoRelease) && target != "" {
		// Before the first stable release there is no manifest, but a version
		// asked for by name, such as the next pre-release, has its own files.
		if named, ok := d.releaseManifest(source, target); ok {
			manifest, err = named, nil
		}
	}
	if err != nil {
		return err
	}
	if target == "" {
		target = manifest.Version
	}
	if _, err := updates.ParseVersion(target); err != nil {
		return fmt.Errorf("target version: %w", err)
	}
	current := strings.TrimSpace(d.version)
	if current == "" {
		current = "0.0.0-dev"
	}
	newer, err := updates.IsNewer(target, current)
	if err != nil {
		return fmt.Errorf("compare versions: %w", err)
	}
	if !newer {
		cmp, _ := updates.Compare(target, current)
		if cmp == 0 {
			fmt.Fprintf(d.out, "Delta Agent %s is up to date.\n", current)
		} else if strings.TrimSpace(opts.version) != "" && !opts.check {
			return errors.New(downgradeGuidance(current, target))
		} else {
			fmt.Fprintf(d.out, "Delta Agent %s is newer than %s; nothing to do.\n", current, target)
		}
		return nil
	}
	if opts.check {
		fmt.Fprintf(d.out, "Delta Agent %s is available (you have %s).\n", target, current)
		if manifest.ReleaseURL != "" {
			fmt.Fprintf(d.out, "Release notes: %s\n", manifest.ReleaseURL)
		}
		if manifest.InstallURL != "" {
			fmt.Fprintf(d.out, "Upgrade with: delta-agent update\n")
		}
		return nil
	}

	exe := strings.TrimSpace(d.exePath)
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("find this binary: %w", err)
		}
	}
	kind, installDir := detectInstall(exe, d.buildInfo, d.hashFile)
	if kind != installScript {
		return errors.New(installGuidance(kind, exe, target, manifest))
	}
	dir := strings.TrimSpace(opts.dir)
	if dir == "" {
		dir = installDir
	}
	if dir == "" {
		dir = filepath.Dir(exe)
	}

	tmpDir, err := os.MkdirTemp("", "delta-agent-update-")
	if err != nil {
		return fmt.Errorf("make temporary folder: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	installer, err := resolveUpdateInstaller(ctx, opts.from, manifest.InstallURL, offline, tmpDir)
	if err != nil {
		return err
	}
	args := []string{"--version", target, "--dir", dir}
	if from := strings.TrimSpace(opts.from); from != "" {
		args = append(args, "--from", from)
	}
	if err := d.runInstall(ctx, installer, args, d.in, d.out, d.errOut); err != nil {
		return fmt.Errorf("run installer: %w", err)
	}
	fmt.Fprintf(d.out, "Installed Delta Agent %s in %s (was %s).\n", target, dir, current)
	fmt.Fprintf(d.out, "Restart the server so it runs the new version: delta-agent service restart, or however you run it.\n")
	fmt.Fprintf(d.out, "A running server keeps the old version until it is restarted. The built-in terminal host keeps its old code while it holds a task's terminal; it is replaced once it holds none. Upgrade runners separately.\n")
	if manifest.ReleaseURL != "" {
		fmt.Fprintf(d.out, "What changed: %s\n", manifest.ReleaseURL)
	}
	return nil
}

type installKind string

const (
	installScript   installKind = "install-script"
	installHomebrew installKind = "homebrew"
	installGo       installKind = "go-install"
	installUnknown  installKind = "unknown"
)

// detectInstall says how the binary at exe was installed. An install-script
// install is recognised by the sibling .delta-agent.sha256 stamp matching the
// binary's SHA-256; Homebrew by its prefix; go install by module build info
// without a commit: a build from a checkout, the release archives among them,
// records one, and a build from the module cache cannot.
func detectInstall(exe string, buildInfo func() (*debug.BuildInfo, bool), hashFile func(string) (string, error)) (installKind, string) {
	if hashFile == nil {
		hashFile = sha256File
	}
	resolved := exe
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		resolved = r
	}
	for _, p := range []string{resolved, exe} {
		stampPath := filepath.Join(filepath.Dir(p), installStampName)
		raw, err := os.ReadFile(stampPath)
		if err != nil {
			continue
		}
		want := strings.TrimSpace(string(raw))
		got, err := hashFile(p)
		if err == nil && want != "" && strings.EqualFold(want, got) {
			return installScript, filepath.Dir(p)
		}
	}
	for _, p := range []string{resolved, exe} {
		if looksHomebrew(p) {
			return installHomebrew, ""
		}
	}
	if buildInfo != nil {
		if info, ok := buildInfo(); ok && info != nil {
			if strings.HasPrefix(info.Main.Path, "deltaagent.app/delta-agent") &&
				info.Main.Version != "" && info.Main.Version != "(devel)" && !builtFromCheckout(info) {
				return installGo, ""
			}
		}
	}
	return installUnknown, ""
}

func builtFromCheckout(info *debug.BuildInfo) bool {
	return slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "vcs.revision" })
}

func looksHomebrew(p string) bool {
	lp := strings.ToLower(filepath.ToSlash(p))
	return strings.Contains(lp, "/cellar/") ||
		strings.Contains(lp, "/homebrew/") ||
		strings.Contains(lp, "/linuxbrew/") ||
		strings.HasPrefix(lp, "/opt/homebrew/")
}

func installGuidance(kind installKind, exe, target string, m updates.Manifest) string {
	switch kind {
	case installHomebrew:
		return fmt.Sprintf("Homebrew manages %s; upgrade it with:\n  brew upgrade delta-agent", exe)
	case installGo:
		return fmt.Sprintf("go install built %s; upgrade it with:\n  go install deltaagent.app/delta-agent/cmd/delta-agent@v%s", exe, target)
	default:
		where := m.ReleaseURL
		if where == "" {
			where = m.InstallURL
		}
		if where != "" {
			return fmt.Sprintf("could not tell how %s was installed; install %s by running install.sh again (the release is at %s)", exe, target, where)
		}
		return fmt.Sprintf("could not tell how %s was installed; install %s by running install.sh again or replacing the binary from the release page", exe, target)
	}
}

// downgradeGuidance answers a request for an older version by name. Update
// only goes forward: the older version may refuse the database this one
// migrated, so going back is a deliberate step with a restore in it.
func downgradeGuidance(current, target string) string {
	return fmt.Sprintf("%s is older than this Delta Agent (%s), and update only goes forward. To go back, stop the server, "+
		"install the older version with install.sh --version %s, and start it. If it refuses the database, it names the backup to restore: "+
		"see \"Going back\" in the operations guide", target, current, target)
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isHTTPURL(raw string) bool {
	return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")
}

// fetchUpdateManifest reads the manifest from an http(s) URL (refused offline)
// or a local path/file URL (allowed offline).
func fetchUpdateManifest(ctx context.Context, source string, offline bool) (updates.Manifest, error) {
	if isHTTPURL(source) {
		if offline {
			return updates.Manifest{}, errUpdateOffline
		}
		return updates.Fetch(ctx, updateHTTPClient(), source)
	}
	return updates.Load(ctx, nil, source)
}

func updateHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second}
}

// resolveUpdateInstaller picks the install script to run: one beside a local
// --from release folder, the manifest's install_url, or the checkout's
// scripts/install.sh. HTTP sources are refused in offline mode.
func resolveUpdateInstaller(ctx context.Context, from, installURL string, offline bool, tmpDir string) (string, error) {
	from = strings.TrimSpace(from)
	installURL = strings.TrimSpace(installURL)
	if from != "" && !isHTTPURL(from) {
		local := strings.TrimPrefix(from, "file://")
		candidate := filepath.Join(local, "install.sh")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			abs, err := filepath.Abs(candidate)
			if err == nil {
				return abs, nil
			}
			return candidate, nil
		}
	}
	if installURL != "" {
		if isHTTPURL(installURL) {
			if offline {
				// Never fall back to an installer that would fetch from its
				// baked release URL: offline mode allows local files only.
				return "", errUpdateOffline
			}
			return downloadUpdateInstaller(ctx, installURL, tmpDir)
		}
		local := strings.TrimPrefix(installURL, "file://")
		if info, err := os.Stat(local); err == nil && info.Mode().IsRegular() {
			abs, err := filepath.Abs(local)
			if err == nil {
				return abs, nil
			}
			return local, nil
		}
	}
	if p, ok := localRepoInstaller(); ok {
		return p, nil
	}
	return "", errors.New("no installer found: the manifest has no install_url and there is no scripts/install.sh here; pass --from <release folder> or --manifest")
}

func localRepoInstaller() (string, bool) {
	if info, err := os.Stat(filepath.Join("scripts", "install.sh")); err == nil && info.Mode().IsRegular() {
		abs, err := filepath.Abs(filepath.Join("scripts", "install.sh"))
		if err == nil {
			return abs, true
		}
	}
	return "", false
}

func downloadUpdateInstaller(ctx context.Context, url, tmpDir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("installer URL: %w", err)
	}
	resp, err := updateHTTPClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("download installer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("download installer: HTTP %d", resp.StatusCode)
	}
	const maxInstallerBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxInstallerBytes+1))
	if err != nil {
		return "", fmt.Errorf("download installer: %w", err)
	}
	if len(raw) > maxInstallerBytes {
		return "", fmt.Errorf("download installer: response exceeds %d bytes", maxInstallerBytes)
	}
	path := filepath.Join(tmpDir, "install.sh")
	if err := os.WriteFile(path, raw, 0o700); err != nil {
		return "", fmt.Errorf("save installer: %w", err)
	}
	return path, nil
}

func runUpdateInstaller(ctx context.Context, installer string, args []string, in io.Reader, out, errOut io.Writer) error {
	cmd := exec.CommandContext(ctx, "sh", append([]string{installer}, args...)...)
	// An upgrade leaves the shell's startup file alone. A variable, since an
	// older release's installer refuses an option it does not know.
	cmd.Env = append(os.Environ(), "DELTA_AGENT_INSTALL_NO_MODIFY_PATH=1")
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}
