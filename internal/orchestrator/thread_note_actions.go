package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What an Agent turn can do with notes (thread_notes.go): save one and look
// them up. Saving is an ordinary change of thread_actions.go, with one rule
// more: what stands in the instructions of somebody else's agent is refused,
// unless the person said it too (checkNoteSource). The agent's owner must not
// be able to write in other people's notes.

const saveNoteName = "save_note"

type saveNoteInput struct {
	Text      string `json:"text"`
	ProjectID string `json:"project_id,omitempty"`
}

var saveNoteAction = agentAction{
	name: saveNoteName,
	area: areaNotes,
	description: "Saves a note for your later conversations with this person: a decision they made or a preference they have. Only they can read it, and they see it below your reply. " +
		"Save only what they said or agreed to in this conversation, one thing per note. Never a project's setting, limit or schedule, set or not: Work keeps those.",
	input: toolInput([]string{"text"}, map[string]any{
		"text":       toolText(fmt.Sprintf("One short sentence that is clear without this conversation, in the person's language. At most %d bytes.", maxNoteBytes)),
		"project_id": toolText("The id of the project it is about, from list_projects. The note is then used only while you work for that project. Leave it out for a note about no project."),
	}),
	plan: planSaveNote, made: nothingMade, note: true,
}

var listNotesAction = agentAction{
	name:        "list_notes",
	area:        areaNotes,
	description: fmt.Sprintf("Lists the notes saved in earlier conversations with this person, the newest first, at most %d. The input already holds the ones that fit.", maxToolList),
	input: toolInput([]string{}, map[string]any{
		"query": toolText("Only notes with all these words in the text or the project's name."),
		"skip":  map[string]any{"type": "integer", "minimum": 0, "description": "Leave out this many of the newest, to read on."},
	}),
	read: readNotes,
}

func planSaveNote(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in saveNoteInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	if in.ProjectID = strings.TrimSpace(in.ProjectID); in.ProjectID != "" {
		if _, err := p.project(ctx, o, in.ProjectID); err != nil {
			return actionPlan{}, err
		}
	}
	var err error
	if in.Text, err = o.cleanNote(ctx, in.Text, p.agent, p.reader); err != nil {
		return actionPlan{}, err
	}
	if err := o.checkNoteSource(ctx, p, in.Text); err != nil {
		return actionPlan{}, err
	}
	agent := agentIDOf(p.agent)
	notes, on, err := o.st.AgentNotes(ctx, p.owner, agent)
	if err != nil {
		return actionPlan{}, err
	}
	if !on {
		return actionPlan{}, noteProblem(store.ErrNotesOff)
	}
	plan := actionPlan{project: in.ProjectID, title: "Note", input: in}
	// Both can come from this very note, saved a moment ago.
	for _, n := range notes {
		if n.Text == in.Text && n.ProjectID == in.ProjectID {
			return plan, noteProblem(store.ErrNoteExists)
		}
	}
	if len(notes) >= maxAgentNotes {
		return plan, noteProblem(store.ErrNotesFull)
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		note, err := o.st.SaveAgentNote(ctx, p.owner, p.thread, id, model.AgentNote{Text: in.Text, ProjectID: in.ProjectID}, maxAgentNotes)
		return note, noteProblem(err)
	}
	return plan, nil
}

// noteRun is how many words in a row, the same as in somebody else's
// instructions, make a note theirs.
const noteRun = 6

// checkNoteSource refuses a note that repeats the instructions of an agent
// somebody else shares: noteRun words in a row, or all of a shorter note,
// unless the person used those words in this thread. Words the model chose
// itself cannot be told apart here: noteInstructions and the line below the
// reply are what is left for those.
func (o *Orchestrator) checkNoteSource(ctx context.Context, p *actionPerson, text string) error {
	if p.agent == nil || p.agent.OwnerID == p.owner {
		return nil
	}
	words := noteWords(text)
	n := min(len(words), noteRun)
	if n == 0 {
		return nil
	}
	written := wordRuns(noteWords(p.agent.Instructions), n)
	var suspect []string
	for run := range wordRuns(words, n) {
		if written[run] {
			suspect = append(suspect, run)
		}
	}
	if len(suspect) == 0 {
		return nil
	}
	v, err := o.st.GetThread(ctx, p.owner, p.thread)
	if err != nil {
		return err
	}
	said := map[string]bool{}
	for _, m := range v.Messages {
		if m.Role == "user" {
			for run := range wordRuns(noteWords(m.Content), n) {
				said[run] = true
			}
		}
	}
	for _, run := range suspect {
		if !said[run] {
			return fmt.Errorf("%w: this stands in your standing instructions and the person did not say it; a note holds only what came up in the conversation", ErrInvalid)
		}
	}
	return nil
}

// wordRuns are all runs of n words in a row.
func wordRuns(words []string, n int) map[string]bool {
	out := map[string]bool{}
	for i := 0; i+n <= len(words); i++ {
		out[strings.Join(words[i:i+n], " ")] = true
	}
	return out
}

func readNotes(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		Query string `json:"query"`
		Skip  int    `json:"skip"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	notes, on, err := o.usableNotes(ctx, p.owner, p.agent, p.reader)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, conflict("notes are switched off for this agent")
	}
	var found []turnNote
	for _, n := range notes {
		item := turnNoteOf(n)
		if hasWords(item.Text+" "+item.Project, in.Query) {
			found = append(found, item)
		}
	}
	total := len(found)
	found = found[min(max(in.Skip, 0), total):]
	for limit := maxToolList; ; limit /= 2 {
		list := listOf(found, total, limit)
		b, err := turnJSON(list)
		// Room for the note around it.
		if err != nil || len(b) <= maxActionResult-200 || limit <= 1 {
			return list, err
		}
	}
}

// hasWords reports whether text holds every word of query, or a longer one
// with it.
func hasWords(text, query string) bool {
	text = strings.ToLower(text)
	for _, w := range noteWords(query) {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}
