package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/textdiff"
)

// Diff modes: the HTML source, or the text a reader sees.
const (
	ArtifactDiffSource = "source"
	ArtifactDiffText   = "text"
)

// ArtifactRestoredEvent is the timeline type of a restore. The event has no
// task: a human restores from the artifact page.
const ArtifactRestoredEvent = "artifact.restored"

// ArtifactDiff compares two versions of an artifact. The line diff is plain
// data: clients show it as escaped text, never as HTML.
type ArtifactDiff struct {
	ArtifactID string                `json:"artifact_id"`
	From       model.ArtifactVersion `json:"from"`
	To         model.ArtifactVersion `json:"to"`
	Mode       string                `json:"mode"`
	// Binary is set when either side is an image: there is no line diff, and
	// Identical says whether the bytes match.
	Binary bool `json:"binary,omitempty"`
	// Changes lists the type, title and description when they differ.
	Changes []ArtifactFieldChange `json:"changes"`
	textdiff.Result
}

// ArtifactFieldChange is one changed metadata field between two versions.
type ArtifactFieldChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// ListArtifactVersions returns an artifact's history newest first: the
// current version, then the kept revisions, without bodies.
func (o *Orchestrator) ListArtifactVersions(ctx context.Context, id string) ([]model.ArtifactVersion, error) {
	versions, err := o.st.ListArtifactVersions(ctx, id)
	if err != nil {
		return nil, artifactLookupError(err, id, 0)
	}
	return versions, nil
}

// GetArtifactRevision returns one version with its body; the current version
// is a valid version too.
func (o *Orchestrator) GetArtifactRevision(ctx context.Context, id string, version int) (*model.ArtifactRevision, error) {
	if version <= 0 {
		return nil, fmt.Errorf("%w: version must be a positive number", ErrInvalid)
	}
	rev, err := o.st.GetArtifactRevision(ctx, id, version)
	if err != nil {
		return nil, artifactLookupError(err, id, version)
	}
	return rev, nil
}

// DiffArtifact compares version from with version to (0: the current one).
// mode is source (the default) or text, the visible text one block per line.
// Past the diff limits the result is TooLarge with a reason instead of hunks.
func (o *Orchestrator) DiffArtifact(ctx context.Context, id string, from, to int, mode string) (*ArtifactDiff, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = ArtifactDiffSource
	}
	if mode != ArtifactDiffSource && mode != ArtifactDiffText {
		return nil, fmt.Errorf("%w: mode must be source or text", ErrInvalid)
	}
	if from <= 0 {
		return nil, fmt.Errorf("%w: from must be a version number", ErrInvalid)
	}
	if to < 0 {
		return nil, fmt.Errorf("%w: to must be a version number, or omitted for the current version", ErrInvalid)
	}
	if to == 0 {
		cur, err := o.GetArtifact(ctx, id)
		if err != nil {
			return nil, err
		}
		to = cur.Version
	}
	a, err := o.GetArtifactRevision(ctx, id, from)
	if err != nil {
		return nil, err
	}
	b, err := o.GetArtifactRevision(ctx, id, to)
	if err != nil {
		return nil, err
	}
	out := &ArtifactDiff{
		ArtifactID: id, From: a.ArtifactVersion, To: b.ArtifactVersion,
		Mode: mode, Changes: artifactFieldChanges(*a, *b),
	}
	if artifactspkg.IsImage(a.Type) || artifactspkg.IsImage(b.Type) {
		out.Binary = true
		out.Identical = artifactspkg.IsImage(a.Type) && artifactspkg.IsImage(b.Type) &&
			bytes.Equal(a.Data, b.Data)
		out.Hunks = []textdiff.Hunk{}
		return out, nil
	}
	left, right := a.HTML, b.HTML
	if mode == ArtifactDiffText {
		left, right = store.ArtifactVisibleText(left), store.ArtifactVisibleText(right)
	}
	out.Result = textdiff.Lines(left, right, textdiff.Options{})
	return out, nil
}

// RestoreArtifact makes a new version equal to an earlier one: its type,
// title, description and body. History is never rewritten: the version it
// replaces becomes a revision like any other, the new version records the one
// it restored, and the library search index follows the restored text.
// Restoring the current version, or one whose content matches it, is a
// conflict.
func (o *Orchestrator) RestoreArtifact(ctx context.Context, id string, version int) (*model.Artifact, error) {
	cur, err := o.GetArtifact(ctx, id)
	if err != nil {
		return nil, err
	}
	if version == cur.Version {
		return nil, fmt.Errorf("%w: v%d is already the current version", ErrConflict, version)
	}
	rev, err := o.GetArtifactRevision(ctx, id, version)
	if err != nil {
		return nil, err
	}
	if rev.Type == cur.Type && rev.Title == cur.Title && rev.Description == cur.Description &&
		rev.HTML == cur.HTML && bytes.Equal(rev.Data, cur.Data) {
		return nil, fmt.Errorf("%w: v%d matches the current version; there is nothing to restore", ErrConflict, version)
	}
	next := *cur
	next.Type, next.Title, next.Description = rev.Type, rev.Title, rev.Description
	next.HTML, next.MIME, next.Data = rev.HTML, rev.MIME, rev.Data
	if err := validateArtifactFields(&next); err != nil {
		return nil, err
	}
	next.UpdatedAt = time.Now().UTC()
	stampArtifactVersion(&next, model.ArtifactByUser, "", "", version)
	updated, err := o.st.UpdateArtifact(ctx, next)
	if err != nil {
		return nil, artifactLookupError(err, id, 0)
	}
	o.timeline(ctx, "", "", ArtifactRestoredEvent, map[string]any{
		"artifact": updated.ID, "title": updated.Title,
		"restored": version, "version": updated.Version,
	})
	o.publishArtifact(events.ArtifactUpdated, updated.TaskID, "", updated.ID)
	return updated, nil
}

// artifactFieldChanges lists the metadata that differs between two versions.
func artifactFieldChanges(a, b model.ArtifactRevision) []ArtifactFieldChange {
	out := []ArtifactFieldChange{}
	for _, f := range []struct{ name, from, to string }{
		{"type", a.Type, b.Type},
		{"title", a.Title, b.Title},
		{"description", a.Description, b.Description},
	} {
		if f.from != f.to {
			out = append(out, ArtifactFieldChange{Field: f.name, From: f.from, To: f.to})
		}
	}
	return out
}

// artifactLookupError maps the store's not-found to the API's, naming a
// version that is unknown or was pruned.
func artifactLookupError(err error, id string, version int) error {
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if version > 0 && errors.Is(err, store.ErrRevisionNotFound) {
		return fmt.Errorf("%w: artifact %s has no version %d (it may have been pruned from the history)", ErrNotFound, id, version)
	}
	return fmt.Errorf("%w: artifact %s", ErrNotFound, id)
}
