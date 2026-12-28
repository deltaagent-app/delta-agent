package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Registry logins let a project's devcontainer install features from, and
// pull base images from, a registry that wants a username and password.
// A login is defined once, in the global settings, for
// one registry host, and shared with every project or only the listed
// ones, like a connection. Its password is sealed with the secrets key and
// opened only while a project the login reaches has its image built: when
// the server itself downloads a feature, it answers that registry's own
// challenge (Basic credentials to the https token service the registry
// names, or to the registry); when the engine pulls an image of that
// registry, the engine gets it for that one pull (container/image_pull.go:
// Docker through its API's X-Registry-Auth header, Podman in a one-pull
// auth file). It is never given to an agent, put in a task's context or
// the engine's arguments, written into a build context or an image,
// logged, or put on the timeline.

const (
	maxRegistryUsername = 256
	maxRegistryPassword = 16 << 10
)

// RegistryLoginInput is a create/update payload. Password is write-only:
// on update an absent password keeps the stored one.
type RegistryLoginInput struct {
	Registry *string `json:"registry"`
	Username *string `json:"username"`
	Password *string `json:"password"`
	// Scope and Projects say which projects it reaches; see
	// model.RegistryLogin.Scope.
	Scope    *string   `json:"scope"`
	Projects *[]string `json:"projects"`
}

// registryLoginView is a stored login without its password, flagged when
// the password cannot be opened.
func (o *Orchestrator) registryLoginView(r store.RegistryLoginRecord) model.RegistryLogin {
	l := r.RegistryLogin
	if box, err := o.sealer(); errors.Is(err, ErrSecretsLocked) {
		l.Locked = true
	} else if err != nil {
		l.Unreadable = true
	} else if _, err := box.Open(r.SealedPassword); err != nil {
		l.Unreadable = true
	}
	if l.Projects == nil {
		l.Projects = []string{}
	}
	return l
}

// registryLoginChanged records a change on the timeline, by registry and
// id only, and tells clients.
func (o *Orchestrator) registryLoginChanged(ctx context.Context, action string, l model.RegistryLogin) {
	payload := map[string]any{"action": action, "registry_login": l.ID, "registry": l.Registry}
	if action != "deleted" {
		shareAudit(payload, l.Scope, l.Projects)
	}
	o.timeline(ctx, "", "", "registry_login.changed", payload)
	o.bus.Publish(events.Event{Type: events.RegistryLoginUpdated})
}

// validRegistryUsername checks a username: Basic credentials cannot carry
// a colon, and no control character goes into a header.
func validRegistryUsername(s string) error {
	switch {
	case s == "":
		return fmt.Errorf("%w: username is required", ErrInvalid)
	case len(s) > maxRegistryUsername:
		return fmt.Errorf("%w: username is longer than %d bytes", ErrInvalid, maxRegistryUsername)
	case strings.Contains(s, ":"):
		return fmt.Errorf("%w: username cannot contain a colon", ErrInvalid)
	case strings.IndexFunc(s, unicode.IsControl) >= 0:
		return fmt.Errorf("%w: username cannot contain control characters", ErrInvalid)
	}
	return nil
}

// registryPassword trims a pasted password and checks it.
func registryPassword(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", fmt.Errorf("%w: password is required", ErrInvalid)
	case len(s) > maxRegistryPassword:
		return "", fmt.Errorf("%w: password is longer than %d bytes", ErrInvalid, maxRegistryPassword)
	}
	return s, nil
}

func registryHost(s string) (string, error) {
	host, ok := container.RegistryHost(s)
	if !ok {
		return "", fmt.Errorf("%w: registry must be a host name with a dot or a port, as a feature reference names it (ghcr.io, registry.example.com:5000), without a path; https only", ErrInvalid)
	}
	return host, nil
}

func duplicateRegistryLogin(err error, registry string) error {
	if errors.Is(err, store.ErrDuplicate) {
		return &DuplicateNameError{Message: fmt.Sprintf("there is already a login for %s", registry)}
	}
	return err
}

func (o *Orchestrator) getRegistryLoginRecord(ctx context.Context, id string) (*store.RegistryLoginRecord, error) {
	r, err := o.st.GetRegistryLogin(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: registry login %s", ErrNotFound, id)
	}
	return r, err
}

// ListRegistryLogins returns every login by registry, never a password.
func (o *Orchestrator) ListRegistryLogins(ctx context.Context) ([]model.RegistryLogin, error) {
	rows, err := o.st.ListRegistryLogins(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.RegistryLogin, 0, len(rows))
	for _, r := range rows {
		out = append(out, o.registryLoginView(r))
	}
	return out, nil
}

// CreateRegistryLogin stores a login with its password sealed.
func (o *Orchestrator) CreateRegistryLogin(ctx context.Context, in RegistryLoginInput) (*model.RegistryLogin, error) {
	var l model.RegistryLogin
	var err error
	if in.Registry == nil {
		return nil, fmt.Errorf("%w: registry is required", ErrInvalid)
	}
	if l.Registry, err = registryHost(*in.Registry); err != nil {
		return nil, err
	}
	if in.Username != nil {
		l.Username = strings.TrimSpace(*in.Username)
	}
	if err := validRegistryUsername(l.Username); err != nil {
		return nil, err
	}
	if in.Password == nil {
		return nil, fmt.Errorf("%w: password is required", ErrInvalid)
	}
	password, err := registryPassword(*in.Password)
	if err != nil {
		return nil, err
	}
	if l.Scope, l.Projects, err = o.applyShare(ctx, model.ShareAll, nil, in.Scope, in.Projects); err != nil {
		return nil, err
	}
	sealed, err := o.sealRegistryPassword(password)
	if err != nil {
		return nil, err
	}
	created, err := o.st.CreateRegistryLogin(ctx, store.RegistryLoginRecord{RegistryLogin: l, SealedPassword: sealed})
	if err != nil {
		return nil, duplicateRegistryLogin(err, l.Registry)
	}
	view := o.registryLoginView(*created)
	o.registryLoginChanged(ctx, "created", view)
	return &view, nil
}

// UpdateRegistryLogin changes the fields the input sets; an absent
// password keeps the stored one.
func (o *Orchestrator) UpdateRegistryLogin(ctx context.Context, id string, in RegistryLoginInput) (*model.RegistryLogin, error) {
	r, err := o.getRegistryLoginRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Registry != nil {
		if r.Registry, err = registryHost(*in.Registry); err != nil {
			return nil, err
		}
	}
	if in.Username != nil {
		r.Username = strings.TrimSpace(*in.Username)
		if err := validRegistryUsername(r.Username); err != nil {
			return nil, err
		}
	}
	if in.Password != nil {
		password, err := registryPassword(*in.Password)
		if err != nil {
			return nil, err
		}
		if r.SealedPassword, err = o.sealRegistryPassword(password); err != nil {
			return nil, err
		}
	}
	if r.Scope, r.Projects, err = o.applyShare(ctx, r.Scope, r.Projects, in.Scope, in.Projects); err != nil {
		return nil, err
	}
	r.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateRegistryLogin(ctx, *r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: registry login %s", ErrNotFound, id)
		}
		return nil, duplicateRegistryLogin(err, r.Registry)
	}
	view := o.registryLoginView(*updated)
	o.registryLoginChanged(ctx, "updated", view)
	return &view, nil
}

// DeleteRegistryLogin removes a login.
func (o *Orchestrator) DeleteRegistryLogin(ctx context.Context, id string) error {
	r, err := o.getRegistryLoginRecord(ctx, id)
	if err != nil {
		return err
	}
	if err := o.st.DeleteRegistryLogin(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: registry login %s", ErrNotFound, id)
		}
		return err
	}
	o.registryLoginChanged(ctx, "deleted", r.RegistryLogin)
	return nil
}

func (o *Orchestrator) sealRegistryPassword(password string) (string, error) {
	box, err := o.sealer()
	if err != nil {
		return "", fmt.Errorf("seal registry password: %w", err)
	}
	sealed, err := box.Seal(password)
	if err != nil {
		return "", fmt.Errorf("seal registry password: %w", err)
	}
	return sealed, nil
}

// registryLoginsFor is how an image build of projectID finds a registry's
// login: the stored one, when it reaches the project, opened only when the
// registry asks for credentials. An empty project (the default image) gets
// only logins shared with every project.
func (o *Orchestrator) registryLoginsFor(projectID string) container.RegistryLogins {
	return func(ctx context.Context, registry string) (*container.RegistryLogin, error) {
		r, err := o.st.GetRegistryLoginFor(ctx, strings.ToLower(registry))
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("registry login for %s: %w", registry, err)
		}
		if !r.Scope.Reaches(r.Projects, projectID) {
			return nil, nil
		}
		box, err := o.sealer()
		if errors.Is(err, ErrSecretsLocked) {
			return nil, fmt.Errorf("the registry login for %s cannot be opened: %w; "+
				"open Delta Agent with the operator's token, then start the task again", r.Registry, ErrSecretsLocked)
		}
		if err != nil {
			return nil, fmt.Errorf("registry login for %s: %w", r.Registry, err)
		}
		password, err := box.Open(r.SealedPassword)
		if err != nil {
			return nil, fmt.Errorf("the registry login for %s cannot be opened with this secrets key: "+
				"enter its password again under Settings, Registry logins", r.Registry)
		}
		return &container.RegistryLogin{Username: r.Username, Password: password}, nil
	}
}

// RegistryLoginsOffline is registryLoginsFor for a command that builds a
// project's image beside the server (delta-agent container build): it reads
// st and opens the secrets key as the server does on its own, with
// [server] token or with auth off. A key locked under token_sha256 opens
// only in the server, and the lookup answers ErrSecretsLocked.
func RegistryLoginsOffline(cfg config.Config, st *store.Store, projectID string) container.RegistryLogins {
	o := &Orchestrator{st: st, log: slog.Default()}
	o.cfg.Store(&cfg)
	return o.registryLoginsFor(projectID)
}
