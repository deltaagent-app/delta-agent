package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Sensitive actions: what an agent may propose and never does by itself.
//
// An action is sensitive by its declaration (agentAction.sensitive), never by
// what its plan answers, so a tool that forgets to ask still cannot run:
//
//   - propose always puts it on a card. No level, permission, limit or flag of
//     the action clears that, and what would refuse the card refuses the call.
//   - acceptAction takes it only from a person with the role, in a signed-in
//     session of their own (SourceReader.SignedIn), who typed what the card
//     asks for, and only as the card shows it.
//   - carryOut runs it only with that decision on record, whoever calls it.
//   - There is no undo by the agent's card: the person proposes or makes the
//     opposite change.
//
// Each proposal, answer and failed attempt is an event of its own, which stays
// when the private thread is deleted (sensitiveEvent).

var (
	// ErrSignedInSession refuses the acceptance of a sensitive action from
	// anything but a person's own signed-in session.
	ErrSignedInSession = errors.New("only you, signed in to Delta Agent in a browser, can accept this: an API token or a token in a header cannot")
	// ErrConfirmation refuses it without the text its card asks for.
	ErrConfirmation = errors.New("to accept this, type the text on the card exactly as it is shown")

	// errNothingToType is a confirm's answer for a card that asks for no typing
	// this time. An empty text without it is a mistake, and accepts nothing.
	errNothingToType = errors.New("nothing to type")

	// errNotAccepted is a mistake in Delta Agent, not something a person did.
	errNotAccepted = fmt.Errorf("%w: this only happens after a person accepted it", ErrHumanGate)
)

// sensitiveAction declares an action that always needs a person. Declaring it
// is enough: nothing in the action's plan has to ask.
type sensitiveAction struct {
	// allowed reports whether a role may accept it: the one that may make the
	// same change in Work. It is asked of who proposes, who accepts, and of
	// their account as it is then. Nobody may while it is missing. refused is
	// what the others hear.
	allowed func(r SourceReader) bool
	refused error
	// confirm is the text the person types to accept it, such as the name of
	// what is deleted, from Work as it is now. nil asks for no typing: enough
	// for what can be put back. errNothingToType says so for this card.
	confirm func(ctx context.Context, o *Orchestrator, act model.AgentAction) (string, error)
	// typed names the values the person types on the card, from its input: the
	// secrets it needs, which the agent cannot give. nil asks for none.
	typed func(input json.RawMessage) []string
	// leave takes the items with these ids off the list that input holds
	// (AgentDecision.LeaveOut). It may only remove what is on it, keeps at least
	// one, and names in the input what was left out. nil: the card has no list.
	leave func(input json.RawMessage, ids []string) (json.RawMessage, error)
	// log is what the events keep of its input. Leave out what the agent wrote:
	// others read them.
	log func(input json.RawMessage) map[string]any
}

// permits returns what is wrong with a reader's role, nil when it may accept.
func (s *sensitiveAction) permits(r SourceReader) error {
	if s.allowed != nil && s.allowed(r) {
		return nil
	}
	if s.refused != nil {
		return s.refused
	}
	return ErrActionRole
}

// sensitiveApproval is why a sensitive action waits. What the turn rests on
// comes first, since the person should know that; the card says that it is
// sensitive in any case (AgentAction.Sensitive).
func sensitiveApproval(rests turnTaint) string {
	switch {
	case rests.untrusted:
		return model.ApprovalUntrusted
	case rests.taskOutput:
		return model.ApprovalTaskOutput
	case rests.workText:
		return model.ApprovalWorkText
	}
	return model.ApprovalSensitive
}

// AgentDecision is a person's answer to a card.
type AgentDecision struct {
	// Decision is accept or reject.
	Decision string
	// Options replaces the options of the task it starts (withOptions).
	Options json.RawMessage
	// Confirm is what they typed, for a card that asks for that.
	Confirm string
	// Typed are the secret values they typed, by the names in
	// model.AgentAction.Typed.
	Typed TypedValues
	// LeaveOut are the items they take off the list of a sensitive action, by id
	// (sensitiveAction.leave).
	LeaveOut []string
	// RunsIn is where they have the project run that it creates: required for
	// one that does, and for no other.
	RunsIn string
}

// TypedValues are secret values a person typed on a card, by name. They go
// from the request to the write that seals them and are never stored, shown or
// logged as they are: every way of printing them leaves the values out.
type TypedValues map[string]string

const typedShown = "[typed values]"

func (TypedValues) String() string               { return typedShown }
func (TypedValues) GoString() string             { return typedShown }
func (TypedValues) LogValue() slog.Value         { return slog.StringValue(typedShown) }
func (TypedValues) MarshalJSON() ([]byte, error) { return json.Marshal(typedShown) }

// checkTyped holds what the person typed to what the card asks for. It names
// only what the card names: a value sent under a wrong name is not repeated.
func checkTyped(a *agentAction, act model.AgentAction, typed TypedValues) error {
	var want []string
	if a.sensitive != nil && a.sensitive.typed != nil {
		want = a.sensitive.typed(act.Input)
	}
	for _, name := range want {
		if typed[name] == "" {
			return fmt.Errorf("%w: type the value of %s on the card", ErrInvalid, name)
		}
	}
	if len(typed) > len(want) {
		return fmt.Errorf("%w: a value was sent that this card does not ask for", ErrInvalid)
	}
	return nil
}

// cardMoved refuses to change something that is not what the card was made for.
func cardMoved(what string) error {
	return conflict("%s was changed after the agent proposed this. Nothing was changed. Reject this card and ask the agent again", what)
}

// withLeftOut is the card without what the person leaves out. That is the only
// way an answer changes what a sensitive action does: everything after it, from
// the typed text to sameAsCard, goes by the shorter list.
func withLeftOut(a *agentAction, act model.AgentAction, ids []string) (model.AgentAction, error) {
	if len(ids) == 0 {
		return act, nil
	}
	if a.sensitive == nil || a.sensitive.leave == nil {
		return act, fmt.Errorf("%w: this action has no list to leave something out of", ErrInvalid)
	}
	input, err := a.sensitive.leave(act.Input, ids)
	if err != nil {
		return act, err
	}
	act.Input = input
	return act, nil
}

func (a *agentAction) needsSession() bool { return a.session || a.sensitive != nil }

// ActionNeedsSession reports whether only a person's own signed-in session can
// accept the action called name.
func ActionNeedsSession(name string) bool {
	a := findAgentAction(name)
	return a != nil && a.needsSession()
}

// maySensitive checks who accepts an action that asks for a signed-in session,
// and what they typed.
// reader is the request's and p.reader the account's, read again just now.
func (o *Orchestrator) maySensitive(ctx context.Context, p *actionPerson, a *agentAction, act model.AgentAction, typed string, reader SourceReader) error {
	if a.needsSession() && !reader.SignedIn {
		return ErrSignedInSession
	}
	if a.sensitive == nil {
		if typed != "" {
			return fmt.Errorf("%w: this action asks for no typed confirmation", ErrInvalid)
		}
		return nil
	}
	for _, r := range []SourceReader{reader, p.reader} {
		if err := a.sensitive.permits(r); err != nil {
			return err
		}
	}
	want, err := "", errNothingToType
	if a.sensitive.confirm != nil {
		want, err = a.sensitive.confirm(ctx, o, act)
	}
	if errors.Is(err, errNothingToType) {
		if typed != "" {
			return fmt.Errorf("%w: this action asks for no typed confirmation", ErrInvalid)
		}
		return nil
	}
	if err != nil {
		return err
	}
	// An empty text would let an empty answer through.
	if want == "" || strings.TrimSpace(typed) != want {
		return ErrConfirmation
	}
	return nil
}

// sameAsCard refuses a sensitive action whose plan, made again on acceptance,
// is another change than the person saw.
func sameAsCard(act model.AgentAction, plan actionPlan) error {
	now, err := json.Marshal(plan.input)
	if err != nil {
		return err
	}
	var card bytes.Buffer
	if err := json.Compact(&card, act.Input); err != nil {
		return err
	}
	if !bytes.Equal(card.Bytes(), now) {
		return conflict("what this card shows is no longer how it is, so nothing was changed. Reject it and ask the agent again")
	}
	return nil
}

// describeSensitive says on a card that it is sensitive, and what to type: the
// text that confirms it and the names of the values it needs.
func (o *Orchestrator) describeSensitive(ctx context.Context, a *model.AgentAction) error {
	does := findAgentAction(a.Name)
	if does == nil || does.sensitive == nil {
		return nil
	}
	a.Sensitive = true
	if a.State != model.ActionWaiting || a.ProjectID != "" && (a.Project == nil || a.Project.Name == "") {
		return nil
	}
	if does.sensitive.typed != nil {
		a.Typed = does.sensitive.typed(a.Input)
	}
	if does.sensitive.confirm == nil {
		return nil
	}
	text, err := does.sensitive.confirm(ctx, o, *a)
	if errors.Is(err, errNothingToType) {
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, store.ErrNotFound) {
		return nil // what it is about is gone: accepting says so
	}
	a.Confirm = text
	return err
}

// sensitiveEvent is the durable record of a step of a sensitive action, none
// for any other: who did it is the actor on ctx, and the agent is named.
func (o *Orchestrator) sensitiveEvent(ctx context.Context, act model.AgentAction, typ string, more map[string]any) []model.TimelineEvent {
	a := findAgentAction(act.Name)
	if a == nil || a.sensitive == nil {
		return nil
	}
	payload := withActingAgent(ctx, map[string]any{"action_id": act.ID, "action": act.Name})
	if act.ProjectID != "" {
		payload["project_id"] = act.ProjectID
		if project, err := o.getProject(ctx, act.ProjectID); err == nil {
			payload["project_name"] = project.Name
		}
	}
	if a.sensitive.log != nil {
		if kept := a.sensitive.log(act.Input); len(kept) > 0 {
			payload["change"] = kept
		}
	}
	maps.Copy(payload, more)
	return []model.TimelineEvent{{Type: typ, Payload: payload}}
}
