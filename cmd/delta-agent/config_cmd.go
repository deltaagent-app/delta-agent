package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// runConfig is `delta-agent config set|unset|check|show`: inspect or change
// config.toml from a script or a container's entrypoint while keeping its
// comments.
func runConfig(args []string) {
	if len(args) == 0 {
		configUsage(os.Stderr)
		os.Exit(2)
	}
	switch args[0] {
	case "set", "unset":
		fs := flag.NewFlagSet("config "+args[0], flag.ExitOnError)
		cfgPath := fs.String("config", "", "configuration file")
		_ = fs.Parse(args[1:])
		if err := configCommand(*cfgPath, args[0], fs.Args(), os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "config %s: %v\n", args[0], err)
			os.Exit(1)
		}
	case "check":
		if code := runConfigCheck(args[1:], os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
	case "show":
		if code := runConfigShow(args[1:], os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
	default:
		configUsage(os.Stderr)
		os.Exit(2)
	}
}

func configUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: delta-agent config set [--config PATH] TABLE.KEY=VALUE…")
	fmt.Fprintln(w, "       delta-agent config unset [--config PATH] TABLE.KEY…")
	fmt.Fprintln(w, "       delta-agent config check [--config PATH] [--json]")
	fmt.Fprintln(w, "       delta-agent config show [--config PATH] [--effective] [--json]")
}

func configCommand(cfgPath, verb string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("name at least one setting, such as server.public_url")
	}
	edits := make([]config.Edit, 0, len(args))
	for _, arg := range args {
		if verb == "unset" {
			edits = append(edits, config.Edit{Key: arg, Unset: true})
			continue
		}
		key, value, ok := strings.Cut(arg, "=")
		if !ok {
			return fmt.Errorf("%q: write TABLE.KEY=VALUE (an empty VALUE is the empty string or list)", arg)
		}
		edits = append(edits, config.Edit{Key: key, Value: value})
	}
	cfg, err := config.Set(cfgPath, edits)
	if err != nil {
		return err
	}
	for _, e := range edits {
		if e.Unset {
			fmt.Fprintf(out, "unset %s\n", e.Key)
		} else if secretSetting(e.Key) {
			fmt.Fprintf(out, "set %s\n", e.Key)
		} else {
			fmt.Fprintf(out, "set %s = %s\n", e.Key, e.Value)
		}
	}
	if err := cfg.Server.CheckExposure(); err != nil {
		fmt.Fprintf(out, "Note: the server will not start like this: %v\n", err)
	}
	fmt.Fprintln(out, "Restart the server to apply.")
	return nil
}

// secretSetting reports a key whose value is not echoed back: a token, or a
// webhook URL, which often carries its own secret.
func secretSetting(key string) bool {
	key = strings.ToLower(key)
	for _, word := range []string{"token", "secret", "password", "webhook"} {
		if strings.Contains(key, word) {
			return true
		}
	}
	return false
}

func runConfigCheck(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", "", "configuration file")
	asJSON := fs.Bool("json", false, "print the findings as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "config check: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	res, err := config.Check(*cfgPath)
	if err != nil {
		fmt.Fprintf(errOut, "config check: %v\n", err)
		return 1
	}
	if *asJSON {
		if res.Issues == nil {
			res.Issues = []config.Issue{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(errOut, "config check: %v\n", err)
			return 1
		}
	} else {
		for _, issue := range res.Issues {
			fmt.Fprintln(out, configIssueText(res.Path, issue))
		}
		if len(res.Issues) == 0 {
			fmt.Fprintf(out, "%s: no problems found\n", res.Path)
		} else {
			errs, warns := 0, 0
			for _, issue := range res.Issues {
				if issue.Severity == config.SeverityError {
					errs++
				} else {
					warns++
				}
			}
			fmt.Fprintf(out, "%s: %d error(s), %d warning(s)\n", res.Path, errs, warns)
		}
	}
	if !res.OK {
		return 1
	}
	return 0
}

func configIssueText(path string, issue config.Issue) string {
	prefix := path
	if issue.Line > 0 {
		prefix = fmt.Sprintf("%s:%d", path, issue.Line)
	}
	text := fmt.Sprintf("%s: %s: %s", prefix, issue.Severity, issue.Message)
	if issue.Accepted != "" {
		text += fmt.Sprintf(" (accepted: %s)", issue.Accepted)
	}
	return text
}

func runConfigShow(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("config show", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", "", "configuration file")
	effective := fs.Bool("effective", false, "show the effective configuration with Settings overrides")
	asJSON := fs.Bool("json", false, "print the configuration as JSON with value sources")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "config show: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	shownPath := *cfgPath
	if shownPath == "" {
		p, err := config.DefaultPath()
		if err != nil {
			fmt.Fprintf(errOut, "config show: %v\n", err)
			return 1
		}
		shownPath = p
	} else {
		shownPath = config.Expand(shownPath)
	}
	file, err := config.LoadReadOnly(*cfgPath)
	if err != nil {
		fmt.Fprintf(errOut, "config show: %v\n", err)
		return 1
	}
	presence, err := config.Presence(shownPath)
	if err != nil {
		fmt.Fprintf(errOut, "config show: %v\n", err)
		return 1
	}
	data := config.ShowData{
		Path: shownPath, Effective: *effective, File: file, Active: file,
		Presence: presence,
	}
	if *effective {
		active, ov, skipped, err := effectiveShowConfig(context.Background(), file)
		if err != nil {
			fmt.Fprintf(errOut, "config show: %v\n", err)
			return 1
		}
		data.Active, data.Overrides, data.Skipped = active, ov, skipped
	}
	if *asJSON {
		raw, err := config.RenderShowJSON(data)
		if err != nil {
			fmt.Fprintf(errOut, "config show: %v\n", err)
			return 1
		}
		_, _ = out.Write(raw)
		return 0
	}
	_, _ = io.WriteString(out, config.RenderShow(data))
	return 0
}

// configIssuesFor runs config.Check for doctor, bug-report and the server's
// health checks. checked is false only when the file could not be read.
func configIssuesFor(path string) (issues []config.Issue, checked bool) {
	if path == "" {
		return nil, false
	}
	res, err := config.Check(path)
	if err != nil {
		return nil, false
	}
	return res.Issues, true
}

// effectiveShowConfig layers stored Settings overrides over file, as the
// server does. A missing database has no overrides; a stored override that no
// longer applies is returned as skipped warnings, as the server skips it.
func effectiveShowConfig(ctx context.Context, file config.Config) (config.Config, config.Overrides, []string, error) {
	st, err := store.OpenReadOnly(ctx, file.Server.DB)
	if errors.Is(err, fs.ErrNotExist) {
		return file, config.Overrides{}, nil, nil
	}
	if err != nil {
		return file, config.Overrides{}, nil, err
	}
	defer st.Close()
	active, ov, err := orchestrator.StoredConfigWithOverrides(ctx, st, file)
	var skipped []string
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				skipped = append(skipped, line)
			}
		}
	}
	return active, ov, skipped, nil
}

// runPaths gives shell helpers the same read-only installation selection
// as serve. Only these non-secret fields may be printed.
func runPaths(args []string) {
	fs := flag.NewFlagSet("paths", flag.ExitOnError)
	file := fs.String("config", "", "configuration file")
	_ = fs.Parse(args)
	if *file == "" {
		p, err := config.DefaultPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		*file = p
	}
	cfg, err := config.LoadReadOnly(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, value := range []string{config.Expand(*file), cfg.Storage.DataDir, cfg.Server.Addr} {
		if strings.ContainsAny(value, "\r\n") {
			fmt.Fprintln(os.Stderr, "paths: unexpected line break")
			os.Exit(1)
		}
		fmt.Println(value)
	}
}
