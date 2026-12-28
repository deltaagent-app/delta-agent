package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/pack"
	"deltaagent.app/delta-agent/internal/store"
)

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }
func (f *stringListFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v != "" {
		*f = append(*f, v)
	}
	return nil
}

func runPack(args []string) {
	if len(args) == 0 {
		packUsage(os.Stderr)
		os.Exit(1)
	}
	switch args[0] {
	case "export":
		runPackExport(args[1:])
	case "preview", "diff":
		runPackPreview(args[1:])
	case "import":
		runPackImport(args[1:])
	case "starters":
		runPackStarters()
	case "help", "-h", "--help":
		packUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "pack: unknown command %q\n", args[0])
		packUsage(os.Stderr)
		os.Exit(1)
	}
}

func runImport(args []string) {
	runPackImport(args)
}

func packUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  delta-agent pack export [flags]       export skills, memories, rubrics or templates
  delta-agent pack preview <SRC>        preview what importing a file, directory or git URL will do
  delta-agent pack import <SRC>         import a pack file, directory or git URL (alias: delta-agent import)
  delta-agent pack starters             list built-in curated starter packs

Export flags:
  --config PATH          configuration file
  --project ID|NAME|PATH project to export from (required when multiple exist)
  --skill ID|NAME        skill to export (repeatable)
  --rubric ID|NAME       rubric to export (repeatable)
  --template ID|NAME     template to export (repeatable)
  --all                  export all active non-builtin items in the project
  --name TEXT            pack name override
  --description TEXT     pack description override
  --format yaml|json|dir output format (default inferred from --out, else yaml)
  --out PATH|-           output path, or - for stdout (default: <name>.pack.yaml)

Import / preview flags:
  --config PATH          configuration file
  --project ID|NAME|PATH target project (required when multiple exist)
  --on-conflict MODE     skip (default), rename or replace
  --clear-unavailable-agent
                         clear agent_kind when not enabled on this install
  --dry-run              preview changes without writing (import only)
`)
}

func runPackStarters() {
	for _, s := range pack.Starters() {
		fmt.Printf("%-20s %s\n", s.ID, s.Description)
	}
}

func runPackExport(args []string) {
	fs := flag.NewFlagSet("pack export", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	projectRef := fs.String("project", "", "project id, name or path")
	var agents, skills, rubrics, templates stringListFlag
	fs.Var(&agents, "agent", "refused: named agents were archived")
	fs.Var(&skills, "skill", "skill id or name (repeatable)")
	fs.Var(&rubrics, "rubric", "rubric id or name (repeatable)")
	fs.Var(&templates, "template", "template id or name (repeatable)")
	all := fs.Bool("all", false, "export all active non-builtin items in the project")
	name := fs.String("name", "", "pack name")
	desc := fs.String("description", "", "pack description")
	format := fs.String("format", "", "yaml, json or dir")
	out := fs.String("out", "", "output file, directory, or - for stdout")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
		os.Exit(1)
	}
	ctx := context.Background()
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack export: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	projID, err := resolveCLIProject(ctx, st, *projectRef)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
		os.Exit(1)
	}
	req, err := buildPackExportRequest(ctx, st, projID, *name, *desc, *all, agents, skills, rubrics, templates)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
		os.Exit(1)
	}
	p, err := orchestrator.ExportPackOffline(ctx, st, projID, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
		os.Exit(1)
	}

	fmtName := strings.ToLower(strings.TrimSpace(*format))
	outPath := strings.TrimSpace(*out)
	if fmtName == "" {
		switch {
		case outPath != "" && strings.EqualFold(filepath.Ext(outPath), ".json"):
			fmtName = "json"
		case outPath != "" && strings.HasSuffix(outPath, string(os.PathSeparator)):
			fmtName = "dir"
		default:
			fmtName = "yaml"
		}
	}
	if outPath == "-" {
		if fmtName == "dir" {
			fmt.Fprintln(os.Stderr, "pack export: --format dir cannot be written to stdout")
			os.Exit(1)
		}
		var raw []byte
		if fmtName == "json" {
			raw, err = p.EncodeJSON()
		} else {
			raw, err = p.EncodeYAML()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
			os.Exit(1)
		}
		_, _ = os.Stdout.Write(raw)
		return
	}
	if outPath == "" {
		stem := pack.Slug(p.Name)
		switch fmtName {
		case "dir":
			outPath = stem
		case "json":
			outPath = stem + ".pack.json"
		default:
			outPath = stem + ".pack.yaml"
		}
	}
	outPath = config.Expand(outPath)
	if fmtName == "dir" {
		if err := pack.WriteDir(outPath, *p); err != nil {
			fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("pack directory written to %s (%d items)\n", outPath, p.ItemCount())
		return
	}
	if err := pack.WriteFile(outPath, *p, fmtName); err != nil {
		fmt.Fprintf(os.Stderr, "pack export: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("pack written to %s (%d items)\n", outPath, p.ItemCount())
}

func runPackPreview(args []string) {
	fs := flag.NewFlagSet("pack preview", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	projectRef := fs.String("project", "", "target project id, name or path")
	_ = fs.Parse(args)

	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "pack preview: give a pack file, directory, starter id or git URL")
		os.Exit(1)
	}
	source := fs.Arg(0)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack preview: %v\n", err)
		os.Exit(1)
	}
	ctx := context.Background()
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack preview: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	projID, err := resolveCLIProject(ctx, st, *projectRef)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack preview: %v\n", err)
		os.Exit(1)
	}
	p, sha, cleanup, err := loadPackSource(ctx, source)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack preview: %v\n", err)
		os.Exit(1)
	}
	if cleanup != nil {
		defer cleanup()
	}
	preview, err := orchestrator.PreviewPackOffline(ctx, cfg, st, projID, p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack preview: %v\n", err)
		os.Exit(1)
	}
	printPackPreview(os.Stdout, preview, sha)
}

func runPackImport(args []string) {
	fs := flag.NewFlagSet("pack import", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	projectRef := fs.String("project", "", "target project id, name or path")
	onConflict := fs.String("on-conflict", orchestrator.PackConflictSkip, "skip, rename or replace")
	clearAgent := fs.Bool("clear-unavailable-agent", false, "clear agent_kind when not enabled on this install")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing")
	_ = fs.Parse(args)

	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "pack import: give a pack file, directory, starter id or git URL")
		os.Exit(1)
	}
	source := fs.Arg(0)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
		os.Exit(1)
	}
	ctx := context.Background()
	p, sha, cleanup, err := loadPackSource(ctx, source)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
		os.Exit(1)
	}
	if cleanup != nil {
		defer cleanup()
	}

	if *dryRun {
		st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pack import: open database: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = st.Close() }()
		projID, err := resolveCLIProject(ctx, st, *projectRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
			os.Exit(1)
		}
		preview, err := orchestrator.PreviewPackOffline(ctx, cfg, st, projID, p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
			os.Exit(1)
		}
		printPackPreview(os.Stdout, preview, sha)
		return
	}

	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, nil)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack import: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()
	projID, err := resolveCLIProject(ctx, st, *projectRef)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
		os.Exit(1)
	}
	res, err := orchestrator.ImportPackOffline(ctx, cfg, st, projID, p, orchestrator.PackImportOptions{
		OnConflict:            *onConflict,
		ClearUnavailableAgent: *clearAgent,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack import: %v\n", err)
		os.Exit(1)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	fmt.Printf("imported pack %q: %d created, %d updated, %d skipped\n",
		res.Name, res.Created, res.Updated, res.Skipped)
}

func loadPackSource(ctx context.Context, raw string) (*pack.Pack, string, func(), error) {
	if starter, ok := pack.FindStarter(raw); ok {
		p := starter.Pack
		return &p, "", nil, nil
	}
	if pack.IsGitURL(raw) {
		src, err := pack.ParseURL(raw, true)
		if err != nil {
			return nil, "", nil, err
		}
		tmp, err := os.MkdirTemp("", "delta-agent-pack-cli-*")
		if err != nil {
			return nil, "", nil, err
		}
		cleanup := func() { _ = os.RemoveAll(tmp) }
		dir := filepath.Join(tmp, "repo")
		sha, err := (pack.Fetcher{AllowLocal: true}).Clone(ctx, src, dir)
		if err != nil {
			cleanup()
			return nil, "", nil, err
		}
		p, err := pack.ReadDir(dir, src.Path)
		if err != nil {
			cleanup()
			return nil, "", nil, err
		}
		return p, sha, cleanup, nil
	}
	p, err := pack.ReadPath(config.Expand(raw))
	return p, "", nil, err
}

func resolveCLIProject(ctx context.Context, st *store.Store, ref string) (string, error) {
	projects, err := st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return "", err
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		var active []string
		for _, p := range projects {
			if !p.Archived {
				active = append(active, p.ID)
			}
		}
		if len(active) == 1 {
			return active[0], nil
		}
		if len(projects) == 1 {
			return projects[0].ID, nil
		}
		return "", errors.New("multiple projects exist; pass --project ID|NAME|PATH")
	}
	expanded := config.Expand(ref)
	for _, p := range projects {
		if p.ID == ref || strings.EqualFold(p.Name, ref) || p.Path == expanded {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("project %q not found", ref)
}

func buildPackExportRequest(ctx context.Context, st *store.Store, projectID, name, desc string, all bool, agents, skills, rubrics, templates []string) (orchestrator.PackExportRequest, error) {
	req := orchestrator.PackExportRequest{
		Name:        name,
		Description: desc,
		All:         all,
	}
	if len(agents) > 0 {
		return req, errors.New("named agents were archived and no longer go into a pack; export their skills and rubrics with --skill and --rubric")
	}
	if len(skills) > 0 {
		list, err := st.ListSkills(ctx, store.SkillFilter{ProjectID: projectID, IncludeArchived: true})
		if err != nil {
			return req, err
		}
		for _, ref := range skills {
			id := ""
			for _, item := range list {
				if item.ID == ref || strings.EqualFold(item.Name, ref) {
					id = item.ID
					break
				}
			}
			if id == "" {
				return req, fmt.Errorf("skill %q not found", ref)
			}
			req.SkillIDs = append(req.SkillIDs, id)
		}
	}
	if len(rubrics) > 0 {
		list, err := st.ListRubrics(ctx, store.RubricFilter{ProjectID: projectID, IncludeArchived: true})
		if err != nil {
			return req, err
		}
		for _, ref := range rubrics {
			id := ""
			for _, item := range list {
				if item.ID == ref || strings.EqualFold(item.Name, ref) {
					id = item.ID
					break
				}
			}
			if id == "" {
				return req, fmt.Errorf("rubric %q not found", ref)
			}
			req.RubricIDs = append(req.RubricIDs, id)
		}
	}
	if len(templates) > 0 {
		list, err := st.ListTemplates(ctx, projectID)
		if err != nil {
			return req, err
		}
		for _, ref := range templates {
			id := ""
			for _, item := range list {
				if item.ID == ref || strings.EqualFold(item.Name, ref) {
					id = item.ID
					break
				}
			}
			if id == "" {
				return req, fmt.Errorf("template %q not found", ref)
			}
			req.TemplateIDs = append(req.TemplateIDs, id)
		}
	}
	return req, nil
}

func printPackPreview(w io.Writer, preview *orchestrator.PackPreview, commitSHA string) {
	title := preview.Name
	if title == "" {
		title = "pack"
	}
	if commitSHA != "" && len(commitSHA) >= 7 {
		fmt.Fprintf(w, "%s (v%d, %s)\n", title, preview.Version, commitSHA[:7])
	} else {
		fmt.Fprintf(w, "%s (v%d)\n", title, preview.Version)
	}
	if preview.Description != "" {
		fmt.Fprintf(w, "%s\n", preview.Description)
	}
	summary := fmt.Sprintf("Summary: %d add, %d conflict, %d unchanged",
		preview.Counts.Add, preview.Counts.Conflict, preview.Counts.Unchanged)
	if preview.Counts.Skip > 0 {
		summary += fmt.Sprintf(", %d left out", preview.Counts.Skip)
	}
	fmt.Fprintf(w, "%s\n\n", summary)
	for _, warn := range preview.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warn)
	}
	if len(preview.Warnings) > 0 {
		fmt.Fprintln(w)
	}
	for _, item := range preview.Items {
		sym, kind := "+", item.Kind
		if kind == "profile" {
			kind = "agent"
		}
		switch item.Action {
		case orchestrator.PackActionSkip:
			sym = "-"
		case orchestrator.PackActionConflict:
			sym = "!"
		case orchestrator.PackActionUnchanged:
			sym = "="
		}
		line := fmt.Sprintf("  %s %-9s %s", sym, kind, item.Name)
		if len(item.Notes) > 0 {
			line += " (" + strings.Join(item.Notes, ", ") + ")"
		}
		fmt.Fprintln(w, line)
		for _, ch := range item.Changes {
			fmt.Fprintf(w, "      %s: %q -> %q\n", ch.Field, ch.Before, ch.After)
		}
	}
}
