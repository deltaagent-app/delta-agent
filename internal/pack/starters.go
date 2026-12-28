package pack

// Starter describes a curated built-in starter pack that users can preview and
// import from the UI or setup wizard.
type Starter struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Pack        Pack   `json:"pack"`
}

// Starters returns copies of the built-in curated starter packs.
func Starters() []Starter {
	return []Starter{
		{
			ID:          "go-review-gate",
			Name:        "Go review gate",
			Description: "A review checklist skill, a change rubric and a review template for Go repositories.",
			Pack: Pack{
				Version:     Version,
				Kind:        Kind,
				Name:        "go-review-gate",
				Description: "Review gate for Go repositories.",
				Skills: []Skill{
					{
						Name:         "Go review checklist",
						Description:  "Check formatting, vet, race safety and idiomatic error handling.",
						WhenToUse:    "When reviewing or finishing a Go change.",
						Instructions: "1. Check `gofmt -l` prints nothing.\n2. Run `go vet ./...` on touched packages.\n3. Verify errors are wrapped with context and sentinel errors match API mappings.\n4. Check goroutines, channels and locks for races (`go test -race` when concurrent code changed).\n5. Ensure new behaviour has focused table-driven tests.",
						Tags:         []string{"go", "review"},
						Group:        "Starter",
					},
				},
				Rubrics: []Rubric{
					{
						Name:        "Go change review",
						Description: "Definition of done for Go repository changes.",
						Criteria: []string{
							"gofmt and go vet are clean",
							"Targeted tests pass for changed packages",
							"Errors and edge cases are handled explicitly",
							"Docs match any changed public behaviour",
						},
					},
				},
				Templates: []Template{
					{
						Name:     "Review current diff",
						Prompt:   "Review the current branch diff against main using the Go review checklist. Report concrete bugs, invariants risks and missing tests.",
						Worktree: BoolPtr(true),
					},
				},
			},
		},
		{
			ID:          "bug-investigator",
			Name:        "Bug investigator",
			Description: "A skill and a rubric for reproducing bugs, isolating root causes and writing regression tests.",
			Pack: Pack{
				Version:     Version,
				Kind:        Kind,
				Name:        "bug-investigator",
				Description: "Root-cause debugging with a regression-test rubric.",
				Skills: []Skill{
					{
						Name:         "Root-cause debugging",
						Description:  "Reproduce, narrow, fix minimally and prove with a regression test.",
						WhenToUse:    "When diagnosing a bug, crash or unexpected behaviour.",
						Instructions: "1. Write down the exact symptom and minimal reproduction command.\n2. Form a hypothesis and verify it with targeted logging or tests.\n3. Fix the underlying cause without unrelated refactors.\n4. Confirm the regression test fails without the fix and passes with it.",
						Tags:         []string{"debugging", "testing"},
						Group:        "Starter",
					},
				},
				Rubrics: []Rubric{
					{
						Name:        "Bug fix verification",
						Description: "Definition of done for bug fixes.",
						Criteria: []string{
							"Root cause is identified and explained",
							"Fix is minimal and scoped to the bug",
							"A regression test covers the failing case",
						},
					},
				},
			},
		},
		{
			ID:          "docs-maintainer",
			Name:        "Docs maintainer",
			Description: "A skill and a rubric that keep guides, READMEs and API references accurate against the code.",
			Pack: Pack{
				Version:     Version,
				Kind:        Kind,
				Name:        "docs-maintainer",
				Description: "Documentation accuracy.",
				Skills: []Skill{
					{
						Name:         "Documentation accuracy",
						Description:  "Check every claim in a document against the source.",
						WhenToUse:    "When writing or updating documentation.",
						Instructions: "1. Verify every flag, route, config key and command against the source before writing.\n2. Run the examples you keep or add.\n3. Keep explanations concise, concrete and free of filler.",
						Tags:         []string{"docs"},
						Group:        "Starter",
					},
				},
				Rubrics: []Rubric{
					{
						Name:        "Documentation check",
						Description: "Definition of done for documentation edits.",
						Criteria: []string{
							"Commands, flags and paths match current source code",
							"Examples are runnable and accurate",
							"Changes stay concise and match repository style",
						},
					},
				},
			},
		},
	}
}

// FindStarter returns the curated starter pack with the given ID.
func FindStarter(id string) (*Starter, bool) {
	for _, s := range Starters() {
		if s.ID == id {
			return &s, true
		}
	}
	return nil, false
}
