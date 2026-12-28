package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// The size of each project's AGENTS.md. The agent CLIs send it with every
// request of every task, so a file that keeps growing costs tokens on every
// step, and Codex reads only its first 32 KiB: what lies past that never
// reaches a Codex task.

const (
	agentsFileName = "AGENTS.md"
	// agentsFileWarnBytes and agentsFileWarnLines are where the check warns.
	agentsFileWarnBytes = 16 << 10
	agentsFileWarnLines = 300
	// codexDocMaxBytes is Codex's default project_doc_max_bytes: it drops
	// whatever AGENTS.md holds past it.
	codexDocMaxBytes = 32 << 10
)

var (
	msgAgentsFileTitle = i18n.Define("server.health.agents.instructions.title", "Agent instructions (AGENTS.md)",
		"Settings › Health: the title of the check of each project's AGENTS.md size. AGENTS.md is a file name: keep it.")
	msgAgentsFileOK = i18n.Define("server.health.agents.instructions.ok",
		"{count, plural, one {# project's AGENTS.md is} other {# projects' AGENTS.md files are}} within {size} and {lines} lines",
		"Settings › Health: a check's finding. {size} is a size such as 16 KiB, {lines} a number. AGENTS.md is a file name: keep it.")
	msgAgentsFileLarge = i18n.Define("server.health.agents.instructions.large",
		"{project}: AGENTS.md is {size} and {lines} lines, above {maxSize} or {maxLines} lines",
		"Settings › Health: a check's finding. {project} is a project's name, {size} and {maxSize} sizes such as 24 KiB, {lines} and {maxLines} numbers. AGENTS.md is a file name: keep it.")
	msgAgentsFileLargeExplain = i18n.Define("server.health.agents.instructions.large.explain",
		"Agents read AGENTS.md with every request of every task, so each extra line costs tokens on every step. It should hold only what most tasks need and point to docs for the rest.",
		"Settings › Health: what a large AGENTS.md means. AGENTS.md is a file name: keep it.")
	msgAgentsFileCutExplain = i18n.Define("server.health.agents.instructions.cut.explain",
		"Agents read AGENTS.md with every request of every task, and Codex reads only its first {limit}: the rest never reaches a Codex task. It should hold only what most tasks need and point to docs for the rest.",
		"Settings › Health: what an AGENTS.md larger than Codex reads means. {limit} is a size such as 32 KiB. AGENTS.md is a file name and Codex a program's name: keep them.")
	msgAgentsFileFix = i18n.Define("server.health.agents.instructions.fix",
		"Move detail and reference material into docs and leave a one-line pointer to each in AGENTS.md",
		"Settings › Health: a fix; a command that lists the file's sections by size is shown beside it. AGENTS.md is a file name: keep it.")
)

// checkAgentInstructions reports the AGENTS.md of the projects Delta Agent
// knows. An unreadable database is the storage checks' to report.
func checkAgentInstructions(ctx context.Context, env checkEnv, rep health.Reporter) {
	projects, err := storedProjects(ctx, env.cfg)
	if err != nil {
		return
	}
	for _, c := range agentInstructionChecks(projects) {
		rep.Check(c)
	}
}

// agentInstructionChecks warns about each project's AGENTS.md past the
// limits and sums up the rest in one line. A project without the file, or
// whose folder is not on this machine (a runner's), is left out.
func agentInstructionChecks(projects []model.Project) []health.Check {
	var out []health.Check
	within := 0
	seen := map[string]bool{}
	for _, p := range projects {
		path := filepath.Join(p.Path, agentsFileName)
		if p.Path == "" || seen[path] {
			continue
		}
		seen[path] = true
		size, lines, err := measureFile(path)
		if err != nil {
			continue
		}
		if size <= agentsFileWarnBytes && lines <= agentsFileWarnLines {
			within++
			continue
		}
		out = append(out, largeAgentsFileCheck(p, path, size, lines))
	}
	if within > 0 {
		c := agentsFileCheck("agents.instructions", health.OK)
		c.Summary, c.SummaryMsg = msgAgentsFileOK.Say(i18n.Args{
			"count": within, "size": kibText(agentsFileWarnBytes), "lines": strconv.Itoa(agentsFileWarnLines),
		})
		out = append([]health.Check{c}, out...)
	}
	return out
}

func agentsFileCheck(id string, status health.Status) health.Check {
	c := health.Check{ID: id, Group: health.GroupAgents, Status: status}
	c.Title, c.TitleMsg = msgAgentsFileTitle.Say(nil)
	return c
}

// largeAgentsFileCheck is the warning for one project's AGENTS.md.
func largeAgentsFileCheck(p model.Project, path string, size int64, lines int) health.Check {
	c := agentsFileCheck("agents.instructions."+p.ID, health.Warn)
	c.Summary, c.SummaryMsg = msgAgentsFileLarge.Say(i18n.Args{
		"project": p.Name, "size": kibText(size), "lines": strconv.Itoa(lines),
		"maxSize": kibText(agentsFileWarnBytes), "maxLines": strconv.Itoa(agentsFileWarnLines),
	})
	if size > codexDocMaxBytes {
		c.Explain, c.ExplainMsg = msgAgentsFileCutExplain.Say(i18n.Args{"limit": kibText(codexDocMaxBytes)})
	} else {
		c.Explain, c.ExplainMsg = msgAgentsFileLargeExplain.Say(nil)
	}
	// The sections by size, largest first: what to move out.
	c.Fix = health.NewFix(msgAgentsFileFix, nil).WithCommand(
		`awk '/^#/{if(h)print n, h; h=$0; n=0} {n+=length($0)+1} END{print n, h}' ` + shellArg(path) + ` | sort -rn | head`)
	return c
}

// measureFile is a regular file's size in bytes and its number of lines.
func measureFile(path string) (int64, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, 0, errors.New(path + " is not a regular file")
	}
	var (
		buf   = make([]byte, 32<<10)
		size  int64
		lines int
		last  byte
	)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			size += int64(n)
			lines += bytes.Count(buf[:n], []byte{'\n'})
			last = buf[n-1]
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, 0, err
		}
	}
	if size > 0 && last != '\n' {
		lines++
	}
	return size, lines, nil
}

// kibText is a file size in KiB, such as 16 KiB or 9.4 KiB.
func kibText(n int64) string {
	kib := float64(n) / 1024
	if n%1024 == 0 || kib >= 100 {
		return fmt.Sprintf("%.0f KiB", kib)
	}
	return fmt.Sprintf("%.1f KiB", kib)
}
