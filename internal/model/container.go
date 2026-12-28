package model

import "deltaagent.app/delta-agent/internal/i18n"

// Container image sources a project chooses (Project.ContainerImageSource).
// They match the container package's Source values.
const (
	// ContainerImageAuto uses the repository's devcontainer when it has one,
	// else the instance's image.
	ContainerImageAuto = "auto"
	// ContainerImageDefault always uses the instance's image.
	ContainerImageDefault = "default"
	// ContainerImageNamed uses Project.ContainerImage.
	ContainerImageNamed = "image"
)

// ProjectContainerImage is the image a project's task containers run in, as
// GET /api/projects/{id}/container-image reports it.
type ProjectContainerImage struct {
	// Enabled reports container isolation on ([container] enabled). The
	// rest says what the project would use when it is off.
	Enabled bool `json:"enabled"`
	// Source and Image are the project's settings.
	Source string `json:"source"`
	// Image is what the project's containers start from; empty with Error.
	Image string `json:"image,omitempty"`
	// Kind is where Image comes from: builtin (Delta Agent's own), configured
	// ([container] image), image (the project's image with the agents
	// added) or devcontainer (the repository's, with the agents added).
	Kind string `json:"kind,omitempty"`
	// Base is the image the agents are added to: the image named, or the
	// tag a devcontainer's Dockerfile build gets.
	Base string `json:"base,omitempty"`
	// Definition is the devcontainer.json read, relative to the project;
	// Dockerfile the Dockerfile it builds.
	Definition string `json:"definition,omitempty"`
	Dockerfile string `json:"dockerfile,omitempty"`
	// ComposeFiles and Service are set when the devcontainer's image is a
	// Docker Compose service's: its files, relative to the project, and the
	// service built or pulled. No other service is started.
	ComposeFiles []string `json:"compose_files,omitempty"`
	Service      string   `json:"service,omitempty"`
	// Features are the devcontainer features installed on the base, in the
	// definition's order until the image is built, then in install order
	// with the version and digest each came from (dependencies included).
	Features []ContainerFeature `json:"features,omitempty"`
	// Notes say what of the definition is not used, or why it is not; once
	// the image is built, also what its features ask for that task
	// containers are not given.
	Notes []string `json:"notes,omitempty"`
	// NotesMsg words each note for the panel, aligned with Notes.
	NotesMsg []*i18n.Msg `json:"notes_msg,omitempty"`
	// Error is why the image cannot be decided; the project's tasks fail to
	// start until it is fixed.
	Error string `json:"error,omitempty"`
	// Status is ready, missing (built or pulled when the next task starts)
	// or outdated (its agents predate Delta Agent's current image; rebuilt at
	// the next start). Empty while isolation is off or when Error is set;
	// "unknown" when the engine did not answer.
	Status string `json:"status,omitempty"`
	// StatusError is the engine's answer when Status is unknown.
	StatusError string `json:"status_error,omitempty"`
	// Runtime is the engine, docker or podman, when it answered.
	Runtime string `json:"runtime,omitempty"`
}

// ContainerFeature is one devcontainer feature of a project's image.
type ContainerFeature struct {
	// Ref is the reference as the definition writes it.
	Ref string `json:"ref"`
	// ID, Version, Resolved (the digest reference or URL it was downloaded
	// from) and Dependency (installed because another feature depends on
	// it) are known once the image is built.
	ID         string `json:"id,omitempty"`
	Version    string `json:"version,omitempty"`
	Resolved   string `json:"resolved,omitempty"`
	Dependency bool   `json:"dependency,omitempty"`
}
