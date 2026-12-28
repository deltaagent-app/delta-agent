package orchestrator

import (
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// Which models suit which work (task_choice.go).
//
// This is the only place that says so. A line is a family of the model
// catalogue ("claude-opus"), or for Gemini, whose versions the catalogue
// cannot order, the id without its version ("gemini-neon"; modelLine).
//
// How the rows were set: a level's lines cost about the same per token on
// one maker's list, and the next level's cost clearly more. So the table is
// also the price ceiling: a line that is not in a level's rows is never taken
// for it because it happens to have room.
//
//	             Claude          OpenAI              Google              open models (OpenCode Go)
//	small        Haiku medium    Luna medium         –                   the flash lines, medium
//	normal       Sonnet medium   Sol medium,         Hydrogen, Helium    the full lines, high
//	                             Terra high          medium
//	hard         Opus high,      Sol high            Neon, Carbon,       GLM, Kimi, DeepSeek Pro,
//	             Sonnet xhigh                        Argon high          Qwen Max, max
//	very hard    Fable high,     Astra high,         Neon, Carbon,       GLM and Kimi, max
//	             Opus xhigh      Sol xhigh           Argon max
//
// An effort is what is asked of the line; a version that does not take it
// gets the nearest lower one it does (takenEffort).

// modelFit is a group of lines that suit a level, at one effort.
type modelFit struct {
	lines  []string
	effort string
	// step orders the rows of one level where no preference and no
	// subscription order decides: 0 is the usual choice, a later one also
	// does the work.
	step int
}

// levelFit is what suits one difficulty.
type levelFit struct {
	fits []modelFit
	// costlier are lines above what the work asks for, at a low effort. They
	// count only when none of fits may run at all (blocked, not allowed, not
	// offered), never because a suited subscription is full.
	costlier []modelFit
	// effort is for a model the person named that is in no row of the level.
	effort string
}

var (
	openFlashLines = []string{"glm-flash", "deepseek-flash", "qwen-flash", "minimax-m-flash", "mimo-flash"}
	openFullLines  = []string{"glm", "deepseek-pro", "qwen-max", "kimi-pro", "minimax-m"}
	geminiMidLines = []string{"gemini-hydrogen", "gemini-helium"}
	geminiTopLines = []string{"gemini-neon", "gemini-carbon", "gemini-argon"}
)

var difficultyFits = map[string]levelFit{
	model.DifficultySmall: {
		effort: "low",
		fits: []modelFit{
			{lines: []string{"claude-haiku", "gpt-luna"}, effort: "medium"},
			{lines: openFlashLines, effort: "medium"},
		},
		costlier: []modelFit{
			{lines: []string{"claude-sonnet", "gpt-terra"}, effort: "low"},
			{lines: geminiMidLines, effort: "low"},
			{lines: openFullLines, effort: "low"},
			{lines: []string{"gpt-sol"}, effort: "low", step: 1},
		},
	},
	model.DifficultyNormal: {
		effort: "medium",
		fits: []modelFit{
			{lines: []string{"claude-sonnet", "gpt-sol"}, effort: "medium"},
			{lines: geminiMidLines, effort: "medium"},
			{lines: openFullLines, effort: "high"},
			{lines: []string{"gpt-terra"}, effort: "high", step: 1},
		},
		costlier: []modelFit{
			{lines: []string{"claude-opus"}, effort: "low"},
			{lines: geminiTopLines, effort: "low"},
		},
	},
	model.DifficultyHard: {
		effort: "high",
		fits: []modelFit{
			{lines: []string{"claude-opus", "gpt-sol"}, effort: "high"},
			{lines: geminiTopLines, effort: "high"},
			{lines: []string{"claude-sonnet"}, effort: "xhigh", step: 1},
			{lines: []string{"glm", "kimi", "kimi-pro", "deepseek-pro", "qwen-max"}, effort: "max", step: 1},
		},
		costlier: []modelFit{
			{lines: []string{"claude-fable", "gpt-astra"}, effort: "medium"},
		},
	},
	model.DifficultyVeryHard: {
		effort: "xhigh",
		fits: []modelFit{
			{lines: []string{"claude-fable", "gpt-astra"}, effort: "high"},
			{lines: []string{"claude-opus", "gpt-sol"}, effort: "xhigh", step: 1},
			{lines: geminiTopLines, effort: "max", step: 1},
			{lines: []string{"glm", "kimi", "kimi-pro"}, effort: "max", step: 2},
		},
	},
}

// fitOf is the row of rows that names line.
func fitOf(rows []modelFit, line string) (modelFit, bool) {
	for _, row := range rows {
		for _, l := range row.lines {
			if l == line {
				return row, true
			}
		}
	}
	return modelFit{}, false
}

var geminiRE = regexp.MustCompile(`^gemini-(?:([0-9]{1,3}(?:\.[0-9]{1,3})?)-)?([a-z]+)$`)

// modelLine is the line and version of a listed model: its family, or for a
// Gemini model the name its maker gave the line. Empty when neither is
// known; such a model is chosen only when the person names it.
func modelLine(m AgentModelOption) (line, version string) {
	if m.Family != "" {
		return m.Family, m.Version
	}
	id := strings.ToLower(m.ID[strings.LastIndex(m.ID, "/")+1:])
	if g := geminiRE.FindStringSubmatch(id); g != nil {
		return "gemini-" + g[2], g[1]
	}
	return "", ""
}
