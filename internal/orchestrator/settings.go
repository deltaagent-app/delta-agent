package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// Runtime settings.
//
// config.toml is the base and is never rewritten here (a new operator token is
// the one thing the server writes there: operator_token.go). A small set of settings can
// be changed live from the settings page; each change is stored as an
// override row (store.ApplySettingsChange), layered over the file with
// config.Overrides.Apply, and published by swapping o.cfg whole. Readers take
// one snapshot through conf() and never see a half-applied change. Server
// address, token, allowed hosts and origins, the herdr session, the terminal
// host's socket and the data directory stay file-only: they are read once at
// start-up. The runtime backend is the exception: it is prepared and swapped
// live by runtime_switch.go.

const (
	// settingsLoadTimeout bounds the boot read of stored overrides.
	settingsLoadTimeout = 5 * time.Second
	// settingsHistoryLimit is how many past changes GET /api/settings lists.
	settingsHistoryLimit = 20

	settingSourceFile     = "file"
	settingSourceOverride = "override"
)

// liveSettings is the layer behind o.cfg. mu serialises changes and guards
// ov and updated; it is a leaf lock held only around the store write, never
// across herdr or git calls.
type liveSettings struct {
	mu sync.Mutex
	// file is config.toml as loaded. Only the operator token changes after
	// New (RotateOperatorToken).
	file    config.Config
	ov      config.Overrides
	updated map[string]time.Time
	// retentionKick runs a retention pass soon after retention_days changes.
	retentionKick chan struct{}
	// trimKick runs a tool output trim pass soon after
	// trim_tool_output_days changes.
	trimKick chan struct{}
}

// conf returns the current effective configuration. The snapshot is shared:
// read it, never modify it. An orchestrator built without New (unit tests)
// reads as the zero Config, as the plain struct field used to.
func (o *Orchestrator) conf() *config.Config {
	if c := o.cfg.Load(); c != nil {
		return c
	}
	return &zeroConfig
}

// zeroConfig backs conf() before any configuration is stored. Never written.
var zeroConfig config.Config

// worktreesEnabled reports whether new tasks and runs may use an isolated
// worktree: [git] worktrees is on (from the file or an override) and a
// worktree root exists.
func (o *Orchestrator) worktreesEnabled() bool {
	return o.wt != nil && o.conf().Git.Worktrees
}

// loadSettings publishes the file configuration with the stored overrides
// layered on top. An override that no longer validates against the file (the
// file changed under it) is skipped with a warning rather than failing the
// boot; resetting the setting removes the row.
func (o *Orchestrator) loadSettings(file config.Config, rows []model.SettingOverride) {
	o.live.file = file.Clone()
	o.live.updated = make(map[string]time.Time)
	o.live.retentionKick = make(chan struct{}, 1)
	o.live.trimKick = make(chan struct{}, 1)
	effective := file.Clone()
	o.cfg.Store(&effective)
	if o.st == nil {
		return
	}
	if rows == nil {
		ctx, cancel := context.WithTimeout(context.Background(), settingsLoadTimeout)
		defer cancel()
		var err error
		rows, err = o.st.ListSettingOverrides(ctx)
		if err != nil {
			// The missing rows may include an offline override. Fail closed.
			effective = file.Clone()
			effective.Network.Offline = true
			o.cfg.Store(&effective)
			o.log.Warn("settings: overrides not loaded; outbound requests disabled", "err", err)
			return
		}
	}
	if len(rows) == 0 {
		return
	}
	applied, accepted := layerSettings(o.live.file, rows, func(key string, err error) {
		o.log.Warn("settings: ignoring stored override", "key", key, "err", err)
	})
	for _, row := range rows {
		if accepted.Has(row.Key) {
			o.live.updated[row.Key] = row.UpdatedAt
		}
	}
	o.live.ov = accepted
	o.cfg.Store(&applied)
	o.log.Info("settings: runtime overrides applied", "keys", strings.Join(accepted.Keys(), ","))
}

// layerSettings applies the stored overrides in rows to file one by one, so
// a row that cannot be read or no longer validates is skipped (and reported
// to skip) without losing the others. It returns the effective configuration
// and the overrides it took.
func layerSettings(file config.Config, rows []model.SettingOverride, skip func(key string, err error)) (config.Config, config.Overrides) {
	var stored, accepted config.Overrides
	for _, row := range rows {
		if err := stored.Decode(row.Key, row.Value); err != nil {
			skip(row.Key, err)
		}
	}
	effective := file.Clone()
	for _, key := range stored.Keys() {
		candidate := accepted.Clone()
		copyOverride(&candidate, stored, key)
		applied, err := candidate.Apply(file)
		if err != nil {
			skip(key, err)
			continue
		}
		effective, accepted = applied, candidate
	}
	return effective, accepted
}

// StartupSettings checks policy before a runtime client or any worker starts.
// Invalid unrelated settings retain their usual warning and file fallback.
func StartupSettings(ctx context.Context, st *store.Store, file config.Config) (config.Config, []model.SettingOverride, error) {
	rows, err := st.ListSettingOverrides(ctx)
	if err != nil {
		return file, nil, err
	}
	effective, _ := layerSettings(file, rows, func(key string, why error) {
		if key == config.KeyNetworkOffline || key == config.KeyPricingRefresh {
			err = fmt.Errorf("%s: %w", key, why)
		}
	})
	if err == nil {
		err = effective.CheckNetwork()
	}
	return effective, rows, err
}

// StoredConfig is the configuration a server started on st now would run
// with: file with every setting Settings stored on top. A stored setting
// that no longer applies is skipped, as the server skips it, and named in
// the error; the configuration is usable either way.
func StoredConfig(ctx context.Context, st *store.Store, file config.Config) (config.Config, error) {
	effective, _, err := StoredConfigWithOverrides(ctx, st, file)
	return effective, err
}

// StoredConfigWithOverrides is StoredConfig and also returns the settings
// overrides that applied, so config show --effective can say which values
// came from Settings. A stored setting that no longer applies is skipped and
// named in the error, as StoredConfig does, and is absent from the overrides.
func StoredConfigWithOverrides(ctx context.Context, st *store.Store, file config.Config) (config.Config, config.Overrides, error) {
	rows, err := st.ListSettingOverrides(ctx)
	if err != nil {
		return file, config.Overrides{}, err
	}
	var skipped []error
	effective, accepted := layerSettings(file, rows, func(key string, err error) {
		skipped = append(skipped, fmt.Errorf("%s: %w", key, err))
	})
	return effective, accepted, errors.Join(skipped...)
}

// copyOverride copies key's override from src into dst.
func copyOverride(dst *config.Overrides, src config.Overrides, key string) {
	raw, err := src.Encode(key)
	if err != nil {
		return
	}
	_ = dst.Decode(key, raw)
}

// SettingValue is one live-editable setting with where its value comes from.
type SettingValue[T int | bool | string | []string | config.QuietHours | config.DesktopRouting | config.OIDCConfig | config.VoiceConfig] struct {
	Value T `json:"value"`
	// FileValue is config.toml's value (after defaults): what a reset
	// returns to.
	FileValue T `json:"file_value"`
	// Source is "file" or "override".
	Source    string     `json:"source"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// EditableSettings are the settings the settings page changes without a
// restart, keyed by the config.toml path each one overrides.
type EditableSettings struct {
	MaxConcurrent SettingValue[int]  `json:"queue.max_concurrent"`
	MaxPerRepo    SettingValue[int]  `json:"queue.max_per_repo"`
	Worktrees     SettingValue[bool] `json:"git.worktrees"`
	Notifications SettingValue[bool] `json:"ui.notifications"`
	RetentionDays SettingValue[int]  `json:"storage.retention_days"`
	// TrimToolOutputDays is how many days after a task finished its tool
	// output is cut to its first and last kilobyte; 0 keeps it whole.
	TrimToolOutputDays SettingValue[int]  `json:"storage.trim_tool_output_days"`
	NetworkOffline     SettingValue[bool] `json:"network.offline"`
	PricingRefresh     SettingValue[bool] `json:"pricing.refresh"`
	// UpdatesCheck is the opt-in daily release check ([updates] check).
	UpdatesCheck SettingValue[bool] `json:"updates.check"`
	// RuntimeBackend is where new agents run: "herdr" or "direct".
	RuntimeBackend SettingValue[string] `json:"runtime.backend"`
	// AgentsAllowed are the agent platforms tasks may use, in the order the
	// settings page lists them.
	AgentsAllowed SettingValue[[]string] `json:"agents.allowed"`
	// AgentsOtherModels are the agent platforms whose model menu also offers
	// another subscription's models.
	AgentsOtherModels SettingValue[[]string] `json:"agents.other_models"`
	// QuietHours hold webhook and push notifications back.
	QuietHours SettingValue[config.QuietHours] `json:"notifications.quiet_hours"`
	// Desktop routes the herdr popup and the in-tab browser notification.
	Desktop SettingValue[config.DesktopRouting] `json:"notifications.desktop"`
	// PublicURL is the origin links in messages point at; "" is
	// http://<server.addr>.
	PublicURL SettingValue[string] `json:"notifications.public_url"`
	// ModulesEnabled are the optional modules that are on everywhere a
	// project does not switch them itself, in catalogue order.
	ModulesEnabled SettingValue[[]string] `json:"modules.enabled"`
	// AuthRequire is whether a password alone signs in: "any" or
	// "strong".
	AuthRequire SettingValue[string] `json:"auth.require"`
	// AuthOIDC is single sign-on's provider, never its client secret.
	AuthOIDC SettingValue[config.OIDCConfig] `json:"auth.oidc"`
}

// WebhookSettingView is one destination as the settings page edits it. The
// endpoint is redacted like every other destination view.
type WebhookSettingView struct {
	WebhookDestinationView
	// Source is "file" when config.toml alone defines it, "override" when
	// the database changed, added or removed it.
	Source string `json:"source"`
	// InFile reports whether config.toml defines a destination of this
	// name: a reset restores it rather than deleting the destination.
	InFile bool `json:"in_file"`
	// Removed marks a config.toml destination an override hides. It
	// receives nothing until it is reset.
	Removed bool `json:"removed"`
	// File is the config.toml version of an overridden destination.
	File      *WebhookDestinationView `json:"file,omitempty"`
	UpdatedAt *time.Time              `json:"updated_at,omitempty"`
}

// WebhookPatch upserts or removes one destination in PATCH /api/settings.
// Omitted fields keep the destination's current value, so an edit of its
// events never needs the secret URL again.
type WebhookPatch struct {
	Name     string    `json:"name"`
	URL      *string   `json:"url,omitempty"`
	Format   *string   `json:"format,omitempty"`
	Events   *[]string `json:"events,omitempty"`
	Projects *[]string `json:"projects,omitempty"`
	// Digest is "" (send at once) or an interval from 5m to 24h.
	Digest           *string `json:"digest,omitempty"`
	IgnoreQuietHours *bool   `json:"ignore_quiet_hours,omitempty"`
	Remove           bool    `json:"remove,omitempty"`
}

// settingsSnapshot is what the settings view needs from the live layer.
type settingsSnapshot struct {
	file    config.Config
	ov      config.Overrides
	updated map[string]time.Time
}

func (o *Orchestrator) settingsSnapshot() settingsSnapshot {
	o.live.mu.Lock()
	defer o.live.mu.Unlock()
	updated := make(map[string]time.Time, len(o.live.updated))
	for k, v := range o.live.updated {
		updated[k] = v
	}
	return settingsSnapshot{file: o.live.file, ov: o.live.ov.Clone(), updated: updated}
}

func (s settingsSnapshot) source(key string) (string, *time.Time) {
	if !s.ov.Has(key) {
		return settingSourceFile, nil
	}
	if at, ok := s.updated[key]; ok {
		return settingSourceOverride, &at
	}
	return settingSourceOverride, nil
}

func intSetting(s settingsSnapshot, key string, value, file int) SettingValue[int] {
	source, at := s.source(key)
	return SettingValue[int]{Value: value, FileValue: file, Source: source, UpdatedAt: at}
}

func boolSetting(s settingsSnapshot, key string, value, file bool) SettingValue[bool] {
	source, at := s.source(key)
	return SettingValue[bool]{Value: value, FileValue: file, Source: source, UpdatedAt: at}
}

func stringSetting(s settingsSnapshot, key string, value, file string) SettingValue[string] {
	source, at := s.source(key)
	return SettingValue[string]{Value: value, FileValue: file, Source: source, UpdatedAt: at}
}

func listSetting(s settingsSnapshot, key string, value, file []string) SettingValue[[]string] {
	source, at := s.source(key)
	return SettingValue[[]string]{
		Value: append([]string{}, value...), FileValue: append([]string{}, file...),
		Source: source, UpdatedAt: at,
	}
}

func (s settingsSnapshot) editable(cfg *config.Config) EditableSettings {
	f := s.file
	return EditableSettings{
		MaxConcurrent: intSetting(s, config.KeyQueueMaxConcurrent, cfg.Queue.MaxConcurrent, f.Queue.MaxConcurrent),
		MaxPerRepo:    intSetting(s, config.KeyQueueMaxPerRepo, cfg.Queue.MaxPerRepo, f.Queue.MaxPerRepo),
		Worktrees:     boolSetting(s, config.KeyGitWorktrees, cfg.Git.Worktrees, f.Git.Worktrees),
		Notifications: boolSetting(s, config.KeyUINotifications, cfg.UI.Notifications, f.UI.Notifications),
		RetentionDays: intSetting(s, config.KeyRetentionDays, cfg.Storage.RetentionDays, f.Storage.RetentionDays),
		TrimToolOutputDays: intSetting(s, config.KeyTrimToolOutputDays,
			cfg.Storage.TrimToolOutputDays, f.Storage.TrimToolOutputDays),
		NetworkOffline:    boolSetting(s, config.KeyNetworkOffline, cfg.Network.Offline, f.Network.Offline),
		PricingRefresh:    boolSetting(s, config.KeyPricingRefresh, cfg.Pricing.RefreshEnabled(), f.Pricing.RefreshEnabled()),
		UpdatesCheck:      boolSetting(s, config.KeyUpdatesCheck, cfg.Updates.Check, f.Updates.Check),
		RuntimeBackend:    stringSetting(s, config.KeyRuntimeBackend, cfg.Runtime.Backend, f.Runtime.Backend),
		AgentsAllowed:     listSetting(s, config.KeyAgentsAllowed, cfg.Agents.Allowed, f.Agents.Allowed),
		AgentsOtherModels: listSetting(s, config.KeyAgentsOtherModels, cfg.Agents.OtherModels, f.Agents.OtherModels),
		QuietHours:        quietHoursSetting(s, cfg.Notifications.QuietHours, f.Notifications.QuietHours),
		Desktop:           desktopSetting(s, cfg.Notifications.Desktop, f.Notifications.Desktop),
		PublicURL:         stringSetting(s, config.KeyPublicURL, cfg.Notifications.PublicURL, f.Notifications.PublicURL),
		ModulesEnabled:    listSetting(s, config.KeyModulesEnabled, cfg.Modules.Keys(), f.Modules.Keys()),
		AuthRequire:       stringSetting(s, config.KeyAuthRequire, cfg.Auth.Require, f.Auth.Require),
		AuthOIDC:          oidcSetting(s, cfg.Auth.OIDC, f.Auth.OIDC),
	}
}

func oidcSetting(s settingsSnapshot, value, file config.OIDCConfig) SettingValue[config.OIDCConfig] {
	source, at := s.source(config.KeyAuthOIDC)
	return SettingValue[config.OIDCConfig]{Value: value.Clone(), FileValue: file.Clone(), Source: source, UpdatedAt: at}
}

func quietHoursSetting(s settingsSnapshot, value, file config.QuietHours) SettingValue[config.QuietHours] {
	source, at := s.source(config.KeyQuietHours)
	return SettingValue[config.QuietHours]{Value: value.Clone(), FileValue: file.Clone(), Source: source, UpdatedAt: at}
}

func desktopSetting(s settingsSnapshot, value, file config.DesktopRouting) SettingValue[config.DesktopRouting] {
	source, at := s.source(config.KeyDesktop)
	return SettingValue[config.DesktopRouting]{Value: value.Clone(), FileValue: file.Clone(), Source: source, UpdatedAt: at}
}

// webhookSettings lists the effective destinations, then the config.toml
// destinations an override removed.
func (s settingsSnapshot) webhookSettings(cfg *config.Config) []WebhookSettingView {
	effective := cfg.Notifications.WebhookDestinations()
	fileDests := s.file.Notifications.WebhookDestinations()
	out := make([]WebhookSettingView, 0, len(effective)+len(fileDests))
	inFile := func(name string) (config.WebhookDestination, bool) {
		for _, d := range fileDests {
			if d.Name == name {
				return d, true
			}
		}
		return config.WebhookDestination{}, false
	}
	for _, d := range effective {
		key := config.WebhookSettingKey(d.Name)
		source, at := s.source(key)
		view := WebhookSettingView{WebhookDestinationView: destinationView(d), Source: source, UpdatedAt: at}
		if fd, ok := inFile(d.Name); ok {
			view.InFile = true
			if source == settingSourceOverride {
				fv := destinationView(fd)
				view.File = &fv
			}
		}
		out = append(out, view)
	}
	for _, fd := range fileDests {
		w, ok := s.ov.Webhooks[fd.Name]
		if !ok || !w.Removed {
			continue
		}
		_, at := s.source(config.WebhookSettingKey(fd.Name))
		fv := destinationView(fd)
		out = append(out, WebhookSettingView{
			WebhookDestinationView: fv, Source: settingSourceOverride,
			InFile: true, Removed: true, File: &fv, UpdatedAt: at,
		})
	}
	return out
}

// settingsInput is a parsed PATCH body.
type settingsInput struct {
	scalars map[string]any // int or bool by key
	// backend is runtime.backend, nil when the body leaves it out.
	backend *string
	// agents is the agents.allowed list, nil when the body leaves it out.
	agents *[]string
	// otherModels is the agents.other_models list, nil when left out.
	otherModels *[]string
	// modules is the modules.enabled list, nil when the body leaves it out.
	modules  *[]string
	webhooks []WebhookPatch
	// quietHours and publicURL are normalized; nil when left out.
	quietHours *config.QuietHours
	publicURL  *string
	// desktop is normalized; its projects are checked against the store
	// by UpdateSettings. nil when left out.
	desktop *config.DesktopRouting
	// authRequire and authOIDC are normalized; nil when left out.
	authRequire *string
	authOIDC    *config.OIDCConfig
}

// parseSettingsPatch checks every key and value type of a PATCH body. A
// restart-only key is refused with what to do instead.
func parseSettingsPatch(raw map[string]json.RawMessage) (settingsInput, error) {
	in := settingsInput{scalars: make(map[string]any)}
	if len(raw) == 0 {
		return in, fmt.Errorf("%w: no settings given (editable: %s)", ErrInvalid, editableKeyList())
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := raw[key]
		if strings.TrimSpace(string(value)) == "null" {
			return in, fmt.Errorf("%w: %s: null is not a value; POST /api/settings/reset returns a setting to config.toml", ErrInvalid, key)
		}
		switch key {
		case config.KeyQueueMaxConcurrent, config.KeyQueueMaxPerRepo, config.KeyRetentionDays, config.KeyTrimToolOutputDays:
			var n int
			if err := json.Unmarshal(value, &n); err != nil {
				return in, fmt.Errorf("%w: %s must be a whole number", ErrInvalid, key)
			}
			in.scalars[key] = n
		case config.KeyGitWorktrees, config.KeyUINotifications, config.KeyNetworkOffline, config.KeyPricingRefresh, config.KeyUpdatesCheck:
			var b bool
			if err := json.Unmarshal(value, &b); err != nil {
				return in, fmt.Errorf("%w: %s must be true or false", ErrInvalid, key)
			}
			in.scalars[key] = b
		case config.KeyRuntimeBackend:
			var backend string
			if err := json.Unmarshal(value, &backend); err != nil {
				return in, fmt.Errorf("%w: %s must be %q or %q", ErrInvalid, key, config.BackendHerdr, config.BackendDirect)
			}
			backend = strings.ToLower(strings.TrimSpace(backend))
			if backend != config.BackendHerdr && backend != config.BackendDirect {
				return in, fmt.Errorf("%w: %s must be %q or %q", ErrInvalid, key, config.BackendHerdr, config.BackendDirect)
			}
			in.backend = &backend
		case config.KeyAgentsAllowed:
			var kinds []string
			if err := json.Unmarshal(value, &kinds); err != nil {
				return in, fmt.Errorf("%w: %s must be a list of agent kinds", ErrInvalid, key)
			}
			for i := range kinds {
				kinds[i] = strings.TrimSpace(kinds[i])
			}
			if kinds == nil {
				kinds = []string{}
			}
			in.agents = &kinds
		case config.KeyAgentsOtherModels:
			var kinds []string
			if err := json.Unmarshal(value, &kinds); err != nil {
				return in, fmt.Errorf("%w: %s must be a list of agent kinds", ErrInvalid, key)
			}
			in.otherModels = &kinds
		case config.KeyQuietHours:
			var q config.QuietHours
			if err := json.Unmarshal(value, &q); err != nil {
				return in, fmt.Errorf("%w: %s must be {enabled, start, end, all_day, timezone}", ErrInvalid, key)
			}
			q, err := config.NormalizeQuietHours(q)
			if err != nil {
				return in, fmt.Errorf("%w: %s: %v", ErrInvalid, key, err)
			}
			in.quietHours = &q
		case config.KeyDesktop:
			var d config.DesktopRouting
			if err := json.Unmarshal(value, &d); err != nil {
				return in, fmt.Errorf("%w: %s must be {projects, ignore_quiet_hours}", ErrInvalid, key)
			}
			d, err := config.NormalizeDesktopRouting(d)
			if err != nil {
				return in, fmt.Errorf("%w: %s: %v", ErrInvalid, key, err)
			}
			in.desktop = &d
		case config.KeyPublicURL:
			var raw string
			if err := json.Unmarshal(value, &raw); err != nil {
				return in, fmt.Errorf("%w: %s must be a URL string, or \"\" for http://<server.addr>", ErrInvalid, key)
			}
			u, err := config.NormalizePublicURL(raw)
			if err != nil {
				return in, fmt.Errorf("%w: %s %v", ErrInvalid, key, err)
			}
			in.publicURL = &u
		case config.KeyAuthRequire:
			var v string
			if err := json.Unmarshal(value, &v); err != nil {
				return in, fmt.Errorf("%w: %s must be %q or %q", ErrInvalid, key, config.RequireAny, config.RequireStrong)
			}
			v, err := config.NormalizeRequire(v)
			if err != nil {
				return in, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			in.authRequire = &v
		case config.KeyAuthOIDC:
			var c config.OIDCConfig
			if err := json.Unmarshal(value, &c); err != nil {
				return in, fmt.Errorf("%w: %s must be {issuer, client_id, label, scopes, allowed_domains, allowed_groups, groups_claim, accounts, default_role}", ErrInvalid, key)
			}
			c, err := config.NormalizeOIDC(c)
			if err != nil {
				return in, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			in.authOIDC = &c
		case config.KeyModulesEnabled:
			var keys []string
			if err := json.Unmarshal(value, &keys); err != nil {
				return in, fmt.Errorf("%w: %s must be a list of module keys", ErrInvalid, key)
			}
			if keys == nil {
				keys = []string{}
			}
			in.modules = &keys
		case config.KeyWebhooks:
			if err := json.Unmarshal(value, &in.webhooks); err != nil {
				return in, fmt.Errorf("%w: %s must be a list of {name, url?, format?, events?, projects?, digest?, ignore_quiet_hours?, remove?}", ErrInvalid, key)
			}
			if len(in.webhooks) == 0 {
				return in, fmt.Errorf("%w: %s: no destinations given", ErrInvalid, key)
			}
		default:
			return in, unknownSettingError(key)
		}
	}
	return in, nil
}

func editableKeyList() string {
	keys := append(config.ScalarSettingKeys(), config.StringSettingKeys()...)
	keys = append(keys, config.ListSettingKeys()...)
	keys = append(keys, config.ObjectSettingKeys()...)
	return strings.Join(append(keys, config.KeyWebhooks), ", ")
}

func unknownSettingError(key string) error {
	if slices.Contains(config.RestartSettings(), key) {
		return fmt.Errorf("%w: %s is read at start-up and cannot change live; edit config.toml and restart the server",
			ErrInvalid, key)
	}
	return fmt.Errorf("%w: %q is not a live setting (editable: %s)", ErrInvalid, key, editableKeyList())
}

// configError turns a validation error from the config package into
// invalid input without its "config: " prefix.
func configError(err error) error {
	return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), "config: "))
}

// UpdateSettings applies a PATCH /api/settings body. Every value is validated
// with config.toml's rules before anything is stored; the change takes effect
// at once and each changed key is recorded on the timeline. A value equal to
// config.toml's clears the override, so the setting follows the file again.
func (o *Orchestrator) UpdateSettings(ctx context.Context, raw map[string]json.RawMessage) (*Settings, error) {
	in, err := parseSettingsPatch(raw)
	if err != nil {
		return nil, err
	}
	// Project filters name projects that exist, checked outside the
	// settings lock: it is a database read.
	for i, p := range in.webhooks {
		if p.Projects == nil || p.Remove {
			continue
		}
		projects, err := o.validRoutingProjects(ctx, *p.Projects)
		if err != nil {
			return nil, fmt.Errorf("%w (%s)", err, strings.TrimSpace(p.Name))
		}
		in.webhooks[i].Projects = &projects
	}
	if in.desktop != nil {
		projects, err := o.validRoutingProjects(ctx, in.desktop.Projects)
		if err != nil {
			return nil, fmt.Errorf("%w (%s)", err, config.KeyDesktop)
		}
		in.desktop.Projects = projects
	}
	if in.authRequire != nil {
		if err := o.checkStrongRequire(ctx, *in.authRequire); err != nil {
			return nil, err
		}
	}
	return o.changeSettings(ctx, "set", func(next *config.Overrides, file config.Config, current *config.Config) error {
		for key, value := range in.scalars {
			setScalarOverride(next, file, key, value)
		}
		if in.backend != nil {
			setStringOverride(next, file, config.KeyRuntimeBackend, *in.backend)
		}
		if in.publicURL != nil {
			setStringOverride(next, file, config.KeyPublicURL, *in.publicURL)
		}
		if in.quietHours != nil {
			if in.quietHours.Equal(file.Notifications.QuietHours) {
				next.QuietHours = nil
			} else {
				q := in.quietHours.Clone()
				next.QuietHours = &q
			}
		}
		if in.desktop != nil {
			if in.desktop.Equal(file.Notifications.Desktop) {
				next.Desktop = nil
			} else {
				d := in.desktop.Clone()
				next.Desktop = &d
			}
		}
		if in.authRequire != nil {
			setStringOverride(next, file, config.KeyAuthRequire, *in.authRequire)
		}
		if in.authOIDC != nil {
			if in.authOIDC.Equal(file.Auth.OIDC) {
				next.AuthOIDC = nil
			} else {
				c := in.authOIDC.Clone()
				next.AuthOIDC = &c
			}
		}
		if in.agents != nil {
			setAgentsOverride(next, file, *in.agents)
		}
		if in.otherModels != nil {
			next.AgentsOtherModels = nil
			if !config.SameAgentKinds(*in.otherModels, file.Agents.OtherModels) {
				kinds := append([]string{}, *in.otherModels...)
				next.AgentsOtherModels = &kinds
			}
		}
		if in.modules != nil {
			setModulesOverride(next, file, *in.modules)
		}
		return applyWebhookPatches(next, file, current, in.webhooks)
	})
}

// ResetSettings drops the overrides of the given keys, so each one returns to
// config.toml's value. notifications.webhooks resets every destination;
// notifications.webhooks.<name> resets one. Resetting a key without an
// override is not an error.
func (o *Orchestrator) ResetSettings(ctx context.Context, keys []string) (*Settings, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: keys is required (editable: %s, or %s.<name>)", ErrInvalid, editableKeyList(), config.KeyWebhooks)
	}
	clean := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if slices.Contains(config.ScalarSettingKeys(), key) || slices.Contains(config.StringSettingKeys(), key) ||
			slices.Contains(config.ListSettingKeys(), key) || slices.Contains(config.ObjectSettingKeys(), key) ||
			key == config.KeyWebhooks {
			clean = append(clean, key)
			continue
		}
		if _, ok := config.WebhookNameFromKey(key); ok {
			clean = append(clean, key)
			continue
		}
		return nil, unknownSettingError(key)
	}
	return o.changeSettings(ctx, "reset", func(next *config.Overrides, _ config.Config, _ *config.Config) error {
		for _, key := range clean {
			if err := next.Clear(key); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalid, err)
			}
		}
		return nil
	}, clean...)
}

// StoredRuntimeConfig layers a stored runtime.backend override onto the file
// configuration at boot. `serve` must build its first client and take the
// runtime lock for the backend Settings last chose; New applies every override
// again for the effective configuration. An invalid or unreadable override
// returns the error, and the caller keeps the file's backend just as
// loadSettings skips the row.
func StoredRuntimeConfig(ctx context.Context, st *store.Store, file config.Config) (config.Config, error) {
	if st == nil {
		return file, nil
	}
	rows, err := st.ListSettingOverrides(ctx)
	if err != nil {
		return file, err
	}
	var ov config.Overrides
	found := false
	for _, row := range rows {
		if row.Key != config.KeyRuntimeBackend {
			continue
		}
		if err := ov.Decode(row.Key, row.Value); err != nil {
			return file, err
		}
		found = true
	}
	if !found {
		return file, nil
	}
	return ov.Apply(file)
}

// changeSettings runs one settings change: edit a copy of the overrides,
// validate it against the file, store the changed rows and their audit
// events in one transaction, then publish the new configuration. forceDelete
// names rows to delete even when no override is loaded for them (a stored
// row the boot skipped as invalid).
func (o *Orchestrator) changeSettings(ctx context.Context, action string,
	edit func(next *config.Overrides, file config.Config, current *config.Config) error,
	forceDelete ...string,
) (*Settings, error) {
	o.live.mu.Lock()
	before := o.conf()
	next := o.live.ov.Clone()
	if err := edit(&next, o.live.file, before); err != nil {
		o.live.mu.Unlock()
		return nil, err
	}
	after, err := next.Apply(o.live.file)
	if err != nil {
		o.live.mu.Unlock()
		return nil, configError(err)
	}
	if err := after.CheckNetwork(); err != nil {
		o.live.mu.Unlock()
		return nil, configError(err)
	}
	var runtimeChange *runtimeBackendChange
	if before.Runtime.Backend != after.Runtime.Backend {
		runtimeChange, err = o.prepareRuntimeBackend(after)
		if err != nil {
			o.live.mu.Unlock()
			return nil, err
		}
	}

	// Millisecond precision, as the store keeps it, so the in-memory
	// updated_at matches what a reload reads back.
	now := time.Now().UTC().Truncate(time.Millisecond)
	change := store.SettingsChange{}
	changedKeys := make([]string, 0)
	keys := mergeKeys(o.live.ov.Keys(), next.Keys())
	for _, key := range keys {
		oldRaw, _ := o.live.ov.Encode(key)
		newRaw, _ := next.Encode(key)
		hadOld, hasNew := o.live.ov.Has(key), next.Has(key)
		if hadOld == hasNew && string(oldRaw) == string(newRaw) {
			continue
		}
		if hasNew {
			change.Set = append(change.Set, model.SettingOverride{Key: key, Value: newRaw, UpdatedAt: now})
		} else {
			change.Delete = append(change.Delete, key)
		}
		changedKeys = append(changedKeys, key)
		change.Events = append(change.Events, model.TimelineEvent{
			Type:      store.SettingsChangedEvent,
			Payload:   settingsEventPayload(key, action, hasNew, before, &after, o.live.file),
			CreatedAt: now,
		})
	}
	for _, key := range forceDelete {
		if key == config.KeyWebhooks || slices.Contains(change.Delete, key) || next.Has(key) {
			continue
		}
		change.Delete = append(change.Delete, key)
	}
	if len(change.Set) == 0 && len(change.Delete) == 0 {
		o.live.mu.Unlock()
		o.abortRuntimeBackend(runtimeChange)
		view := o.Settings(ctx)
		return &view, nil
	}
	if err := o.st.ApplySettingsChange(ctx, change); err != nil {
		o.live.mu.Unlock()
		o.abortRuntimeBackend(runtimeChange)
		return nil, err
	}
	o.live.ov = next
	for _, row := range change.Set {
		o.live.updated[row.Key] = row.UpdatedAt
	}
	for _, key := range change.Delete {
		delete(o.live.updated, key)
	}
	o.cfg.Store(&after)
	o.live.mu.Unlock()

	if runtimeChange != nil {
		o.installRuntimeBackend(runtimeChange)
	}
	if len(changedKeys) > 0 {
		o.log.Info("settings: changed", "action", action, "keys", strings.Join(changedKeys, ","))
		o.settingsApplied(before, &after)
		o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	}
	view := o.Settings(ctx)
	return &view, nil
}

// settingsApplied starts whatever a new value needs to take effect without a
// restart. Everything else reads o.conf() when it runs.
func (o *Orchestrator) settingsApplied(before, after *config.Config) {
	if before.Queue != after.Queue {
		// Raised limits admit queued work now rather than at the next tick.
		o.kickQueue()
	}
	if after.Storage.RetentionDays > 0 && before.Storage.RetentionDays != after.Storage.RetentionDays {
		select {
		case o.live.retentionKick <- struct{}{}:
		default:
		}
	}
	if after.Storage.TrimToolOutputDays > 0 && before.Storage.TrimToolOutputDays != after.Storage.TrimToolOutputDays {
		select {
		case o.live.trimKick <- struct{}{}:
		default:
		}
	}
	if before.Network != after.Network {
		if after.Network.Offline {
			for _, rc := range o.connectedRunners() {
				rc.cancel()
			}
		} else {
			select {
			case o.trackerKick <- struct{}{}:
			default:
			}
		}
		o.kickQueue()
	}
	if before.Network != after.Network || !reflect.DeepEqual(before.Notifications, after.Notifications) {
		// Pending retries look their destination up again when they run.
		o.hooks.wake()
	}
	if before.Updates != after.Updates || (before.Network.Offline && !after.Network.Offline) {
		o.kickUpdateCheck()
	}
}

func mergeKeys(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, key := range b {
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// setScalarOverride stores value for key, or clears the override when the
// value equals config.toml's.
func setScalarOverride(next *config.Overrides, file config.Config, key string, value any) {
	switch key {
	case config.KeyQueueMaxConcurrent:
		next.MaxConcurrent = overrideUnlessFile(value.(int), file.Queue.MaxConcurrent)
	case config.KeyQueueMaxPerRepo:
		next.MaxPerRepo = overrideUnlessFile(value.(int), file.Queue.MaxPerRepo)
	case config.KeyRetentionDays:
		next.RetentionDays = overrideUnlessFile(value.(int), file.Storage.RetentionDays)
	case config.KeyTrimToolOutputDays:
		next.TrimToolOutputDays = overrideUnlessFile(value.(int), file.Storage.TrimToolOutputDays)
	case config.KeyGitWorktrees:
		next.Worktrees = overrideUnlessFile(value.(bool), file.Git.Worktrees)
	case config.KeyNetworkOffline:
		next.NetworkOffline = overrideUnlessFile(value.(bool), file.Network.Offline)
	case config.KeyPricingRefresh:
		next.PricingRefresh = overrideUnlessFile(value.(bool), file.Pricing.RefreshEnabled())
	case config.KeyUpdatesCheck:
		next.UpdatesCheck = overrideUnlessFile(value.(bool), file.Updates.Check)
	case config.KeyUINotifications:
		next.Notifications = overrideUnlessFile(value.(bool), file.UI.Notifications)
	}
}

// setStringOverride stores a string setting, or clears the override when it
// equals config.toml's value.
func setStringOverride(next *config.Overrides, file config.Config, key, value string) {
	switch key {
	case config.KeyRuntimeBackend:
		next.RuntimeBackend = overrideUnlessFile(value, file.Runtime.Backend)
	case config.KeyPublicURL:
		next.PublicURL = overrideUnlessFile(value, file.Notifications.PublicURL)
	case config.KeyAuthRequire:
		next.AuthRequire = overrideUnlessFile(value, file.Auth.Require)
	}
}

// setAgentsOverride stores the agent platform list, or clears the override
// when it names the same kinds as config.toml, in any order.
func setAgentsOverride(next *config.Overrides, file config.Config, kinds []string) {
	if config.SameAgentKinds(kinds, file.Agents.Allowed) {
		next.AgentsAllowed = nil
		return
	}
	list := append([]string{}, kinds...)
	next.AgentsAllowed = &list
}

// setModulesOverride stores the global module list, or clears the override
// when it names the same modules config.toml turns on. Apply validates the
// keys.
func setModulesOverride(next *config.Overrides, file config.Config, keys []string) {
	if config.SameModules(keys, file.Modules.Keys()) && !hasUnknownModule(keys) {
		next.ModulesEnabled = nil
		return
	}
	list := append([]string{}, keys...)
	next.ModulesEnabled = &list
}

// hasUnknownModule reports a key that names no module, so the override is
// kept and Apply refuses it instead of the comparison ignoring it.
func hasUnknownModule(keys []string) bool {
	_, _, ok := modules.Normalize(keys)
	return !ok
}

func overrideUnlessFile[T comparable](value, file T) *T {
	if value == file {
		return nil
	}
	return &value
}

// applyWebhookPatches upserts and removes destinations. An upsert starts from
// the destination's current value (or config.toml's when an override removed
// it), so omitted fields, the URL above all, are kept. A destination equal to
// its config.toml version needs no override.
func applyWebhookPatches(next *config.Overrides, file config.Config, current *config.Config, patches []WebhookPatch) error {
	seen := make(map[string]bool, len(patches))
	for _, p := range patches {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			return fmt.Errorf("%w: %s: name is required", ErrInvalid, config.KeyWebhooks)
		}
		if seen[name] {
			return fmt.Errorf("%w: %s: %q is listed twice", ErrInvalid, config.KeyWebhooks, name)
		}
		seen[name] = true
		fileDest, inFile := file.Notifications.WebhookDestination(name)
		cur, exists := current.Notifications.WebhookDestination(name)
		if next.Webhooks == nil {
			next.Webhooks = make(map[string]config.WebhookOverride)
		}
		if p.Remove {
			if !exists {
				return fmt.Errorf("%w: webhook destination %q", ErrNotFound, name)
			}
			if inFile {
				next.Webhooks[name] = config.WebhookOverride{Removed: true}
			} else {
				delete(next.Webhooks, name)
			}
			continue
		}
		var w config.WebhookOverride
		switch {
		case exists:
			w = webhookOverrideOf(cur)
		case inFile:
			w = webhookOverrideOf(fileDest)
		}
		if p.URL != nil {
			w.URL = strings.TrimSpace(*p.URL)
			if w.URL == "" {
				return fmt.Errorf("%w: %s (%s): url cannot be empty; remove the destination instead", ErrInvalid, config.KeyWebhooks, name)
			}
		}
		if w.URL == "" {
			return fmt.Errorf("%w: %s (%s): url is required for a new destination", ErrInvalid, config.KeyWebhooks, name)
		}
		if p.Format != nil {
			w.Format = *p.Format
		}
		format, err := config.NormalizeWebhookFormat(w.Format)
		if err != nil {
			return fmt.Errorf("%w: %s (%s): format: %v", ErrInvalid, config.KeyWebhooks, name, err)
		}
		w.Format = format
		// The URL is checked against the format: a change of either can
		// make the pair invalid (an https URL with format email).
		if err := config.ValidateDestinationURL(w.Format, w.URL); err != nil {
			return fmt.Errorf("%w: %s (%s): url: %v", ErrInvalid, config.KeyWebhooks, name, err)
		}
		if p.Events != nil {
			w.Events = *p.Events
		}
		if w.Events, err = config.NormalizeWebhookEvents(w.Events); err != nil {
			return fmt.Errorf("%w: %s (%s): events: %v", ErrInvalid, config.KeyWebhooks, name, err)
		}
		if p.Projects != nil {
			if w.Projects, err = config.NormalizeProjects(*p.Projects); err != nil {
				return fmt.Errorf("%w: %s (%s): %v", ErrInvalid, config.KeyWebhooks, name, err)
			}
		}
		if p.Digest != nil {
			if w.Digest, err = config.NormalizeDigest(*p.Digest); err != nil {
				return fmt.Errorf("%w: %s (%s): %v", ErrInvalid, config.KeyWebhooks, name, err)
			}
		}
		if p.IgnoreQuietHours != nil {
			w.IgnoreQuietHours = *p.IgnoreQuietHours
		}
		if inFile && sameWebhookOverride(w, webhookOverrideOf(fileDest)) {
			delete(next.Webhooks, name)
			continue
		}
		next.Webhooks[name] = w
	}
	return nil
}

// webhookOverrideOf is a destination as an override stores it.
func webhookOverrideOf(d config.WebhookDestination) config.WebhookOverride {
	return config.WebhookOverride{
		URL: d.URL, Format: d.Format, Events: append([]string(nil), d.Events...),
		Projects: append([]string(nil), d.Projects...), Digest: d.Digest, IgnoreQuietHours: d.IgnoreQuietHours,
	}
}

func sameWebhookOverride(a, b config.WebhookOverride) bool {
	return a.URL == b.URL && a.Format == b.Format && slices.Equal(a.Events, b.Events) &&
		slices.Equal(a.Projects, b.Projects) && a.Digest == b.Digest && a.IgnoreQuietHours == b.IgnoreQuietHours
}

// settingsEventPayload describes one changed key for the timeline. A
// destination is described by its redacted endpoint, format and events; its
// URL never reaches the event table.
func settingsEventPayload(key, action string, override bool, before, after *config.Config, file config.Config) map[string]any {
	source := settingSourceFile
	if override {
		source = settingSourceOverride
	}
	payload := map[string]any{"key": key, "action": action, "source": source}
	if name, ok := config.WebhookNameFromKey(key); ok {
		from, hadFrom := before.Notifications.WebhookDestination(name)
		to, hasTo := after.Notifications.WebhookDestination(name)
		payload["from"] = nil
		payload["to"] = nil
		if hadFrom {
			payload["from"] = destinationView(from)
		}
		if hasTo {
			payload["to"] = destinationView(to)
		}
		if hadFrom && hasTo && from.URL != to.URL {
			payload["url_changed"] = true
		}
		if !hasTo && hadFrom {
			payload["action"] = "remove"
			if action == "reset" {
				payload["action"] = "reset"
			}
		}
		if _, inFile := file.Notifications.WebhookDestination(name); !inFile && !hadFrom {
			payload["action"] = "add"
		}
		return payload
	}
	payload["from"] = scalarValue(before, key)
	payload["to"] = scalarValue(after, key)
	return payload
}

func scalarValue(c *config.Config, key string) any {
	switch key {
	case config.KeyQueueMaxConcurrent:
		return c.Queue.MaxConcurrent
	case config.KeyQueueMaxPerRepo:
		return c.Queue.MaxPerRepo
	case config.KeyGitWorktrees:
		return c.Git.Worktrees
	case config.KeyNetworkOffline:
		return c.Network.Offline
	case config.KeyPricingRefresh:
		return c.Pricing.RefreshEnabled()
	case config.KeyUpdatesCheck:
		return c.Updates.Check
	case config.KeyUINotifications:
		return c.UI.Notifications
	case config.KeyRetentionDays:
		return c.Storage.RetentionDays
	case config.KeyTrimToolOutputDays:
		return c.Storage.TrimToolOutputDays
	case config.KeyRuntimeBackend:
		return c.Runtime.Backend
	case config.KeyAgentsAllowed:
		return append([]string{}, c.Agents.Allowed...)
	case config.KeyAgentsOtherModels:
		return append([]string{}, c.Agents.OtherModels...)
	case config.KeyQuietHours:
		return c.Notifications.QuietHours.Clone()
	case config.KeyDesktop:
		return c.Notifications.Desktop.Clone()
	case config.KeyPublicURL:
		return c.Notifications.PublicURL
	case config.KeyModulesEnabled:
		return c.Modules.Keys()
	case config.KeyAuthRequire:
		return c.Auth.Require
	case config.KeyAuthOIDC:
		return c.Auth.OIDC.Clone()
	case config.KeyVoice:
		return voiceEventValue(c.Voice)
	}
	return nil
}

// voiceEventValue is the dictation endpoint as settings history keeps it:
// its host, never the path or query a URL can carry a token in.
func voiceEventValue(v config.VoiceConfig) map[string]any {
	host := ""
	if u, ok := voiceURL(v); ok {
		host = u.Host
	}
	return map[string]any{"host": host, "provider": v.Provider, "model": v.Model, "language": v.Language}
}

// settingsHistory lists recent settings changes for the settings page. A
// read failure leaves the list empty rather than failing the page.
func (o *Orchestrator) settingsHistory(ctx context.Context) []model.TimelineEvent {
	if o.st == nil {
		return []model.TimelineEvent{}
	}
	events, err := o.st.ListSettingsEvents(ctx, settingsHistoryLimit)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			o.log.Debug("settings: history", "err", err)
		}
		return []model.TimelineEvent{}
	}
	return events
}
