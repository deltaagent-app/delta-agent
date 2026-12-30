package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/modules"
)

// Runtime settings. config.toml stays the base; the settings page stores
// overrides in the database and the server layers them on top at start-up and
// after every change. The file is never rewritten: the TOML encoder would drop
// its comments. Each key names the config.toml field it overrides.
const (
	KeyQueueMaxConcurrent = "queue.max_concurrent"
	KeyQueueMaxPerRepo    = "queue.max_per_repo"
	KeyGitWorktrees       = "git.worktrees"
	KeyNetworkOffline     = "network.offline"
	KeyPricingRefresh     = "pricing.refresh"
	KeyUpdatesCheck       = "updates.check"
	KeyUINotifications    = "ui.notifications"
	KeyRetentionDays      = "storage.retention_days"
	KeyTrimToolOutputDays = "storage.trim_tool_output_days"
	// KeyRuntimeBackend switches where new agents run: an external herdr
	// session or the built-in terminal host. It applies live while no task
	// runs.
	KeyRuntimeBackend = "runtime.backend"
	// KeyAgentsAllowed is the list of agent platforms tasks may use.
	KeyAgentsAllowed = "agents.allowed"
	// KeyAgentsOtherModels is the list of agent platforms whose model menu
	// also offers another subscription's models.
	KeyAgentsOtherModels = "agents.other_models"
	// KeyModulesEnabled is the global list of optional modules that are on.
	KeyModulesEnabled = "modules.enabled"
	// KeyWebhooks is the whole destination list. One destination's override
	// is stored under KeyWebhooks + "." + its name.
	KeyWebhooks = "notifications.webhooks"
	// KeyQuietHours is [notifications.quiet_hours], stored whole.
	KeyQuietHours = "notifications.quiet_hours"
	// KeyPublicURL is [notifications] public_url, the link base of messages.
	KeyPublicURL = "notifications.public_url"
	// KeyDesktop is [notifications.desktop], stored whole.
	KeyDesktop = "notifications.desktop"
	// KeyAuthRequire is [auth] require: whether a password alone signs in.
	KeyAuthRequire = "auth.require"
	// KeyAuthOIDC is [auth.oidc], stored whole (never its client secret).
	KeyAuthOIDC = "auth.oidc"
	// KeyVoice is [voice]'s endpoint (transcribe_url, provider, model,
	// language), stored whole; never api_key_file or a key.
	KeyVoice = "voice"
)

// ScalarSettingKeys are the editable settings with a single int or bool value,
// in display order.
func ScalarSettingKeys() []string {
	return []string{KeyQueueMaxConcurrent, KeyQueueMaxPerRepo, KeyGitWorktrees, KeyUINotifications, KeyNetworkOffline, KeyPricingRefresh, KeyUpdatesCheck, KeyRetentionDays, KeyTrimToolOutputDays}
}

// StringSettingKeys are the editable settings whose value is a string, in
// display order.
func StringSettingKeys() []string {
	return []string{KeyRuntimeBackend, KeyPublicURL, KeyAuthRequire}
}

// ObjectSettingKeys are the editable settings whose value is an object,
// stored and replaced whole.
func ObjectSettingKeys() []string {
	return []string{KeyQuietHours, KeyDesktop, KeyAuthOIDC, KeyVoice}
}

// ListSettingKeys are the editable settings whose value is a list, in display
// order.
func ListSettingKeys() []string {
	return []string{KeyAgentsAllowed, KeyAgentsOtherModels, KeyModulesEnabled}
}

// RestartSettings are read once at start-up and stay file-only: the listener,
// auth and host checks, the herdr session, the terminal host's socket and where
// state lives. Changing one means editing config.toml and restarting.
func RestartSettings() []string {
	return schema.restartSettings()
}

// WebhookSettingKey is the override key of one destination.
func WebhookSettingKey(name string) string { return KeyWebhooks + "." + name }

// WebhookNameFromKey returns the destination name of a per-destination key.
func WebhookNameFromKey(key string) (string, bool) {
	name, ok := strings.CutPrefix(key, KeyWebhooks+".")
	return name, ok && name != ""
}

// ErrUnknownSetting is returned for a key that is neither editable nor a
// destination key.
var ErrUnknownSetting = errors.New("unknown setting")

// Overrides are the runtime values layered over config.toml. A nil field or a
// missing destination keeps the file's value.
type Overrides struct {
	MaxConcurrent *int
	MaxPerRepo    *int
	Worktrees     *bool
	Notifications *bool
	RetentionDays *int
	// TrimToolOutputDays replaces [storage] trim_tool_output_days.
	TrimToolOutputDays *int
	NetworkOffline     *bool
	PricingRefresh     *bool
	UpdatesCheck       *bool
	// RuntimeBackend replaces [runtime] backend ("herdr" or "direct").
	RuntimeBackend *string
	// AgentsAllowed replaces [agents] allowed. A non-nil empty list is an
	// override too: no agent platform is configured.
	AgentsAllowed *[]string
	// AgentsOtherModels replaces [agents] other_models. A non-nil empty list
	// is an override too: every switch is off.
	AgentsOtherModels *[]string
	// QuietHours replaces [notifications.quiet_hours] whole.
	QuietHours *QuietHours
	// PublicURL replaces [notifications] public_url.
	PublicURL *string
	// Desktop replaces [notifications.desktop] whole.
	Desktop *DesktopRouting
	// ModulesEnabled replaces [modules] enabled. A non-nil empty list is an
	// override too: every optional module is off.
	ModulesEnabled *[]string
	// AuthRequire replaces [auth] require.
	AuthRequire *string
	// AuthOIDC replaces [auth.oidc] whole.
	AuthOIDC *OIDCConfig
	// Voice replaces [voice]'s endpoint whole; api_key_file stays the
	// file's.
	Voice *VoiceConfig
	// Webhooks maps a destination name to its override: a replacement for a
	// destination config.toml defines, a destination only the database
	// defines, or a tombstone that hides a file destination.
	Webhooks map[string]WebhookOverride
}

// WebhookOverride is one destination as the database stores it. The URL is
// the secret: it is stored here because the file cannot be rewritten, never
// returned by the API and never written to the timeline.
type WebhookOverride struct {
	Removed          bool     `json:"removed,omitempty"`
	URL              string   `json:"url,omitempty"`
	Format           string   `json:"format,omitempty"`
	Events           []string `json:"events,omitempty"`
	Projects         []string `json:"projects,omitempty"`
	Digest           string   `json:"digest,omitempty"`
	IgnoreQuietHours bool     `json:"ignore_quiet_hours,omitempty"`
}

// Clone returns a deep copy, so a published snapshot is never mutated.
func (ov Overrides) Clone() Overrides {
	out := Overrides{
		MaxConcurrent:      clonePtr(ov.MaxConcurrent),
		MaxPerRepo:         clonePtr(ov.MaxPerRepo),
		Worktrees:          clonePtr(ov.Worktrees),
		Notifications:      clonePtr(ov.Notifications),
		RetentionDays:      clonePtr(ov.RetentionDays),
		TrimToolOutputDays: clonePtr(ov.TrimToolOutputDays),
		RuntimeBackend:     clonePtr(ov.RuntimeBackend),
		PublicURL:          clonePtr(ov.PublicURL),
		AuthRequire:        clonePtr(ov.AuthRequire),
		Voice:              clonePtr(ov.Voice),
		NetworkOffline:     clonePtr(ov.NetworkOffline),
		PricingRefresh:     clonePtr(ov.PricingRefresh),
		UpdatesCheck:       clonePtr(ov.UpdatesCheck),
	}
	if ov.AuthOIDC != nil {
		o := ov.AuthOIDC.Clone()
		out.AuthOIDC = &o
	}
	if ov.QuietHours != nil {
		q := ov.QuietHours.Clone()
		out.QuietHours = &q
	}
	if ov.Desktop != nil {
		d := ov.Desktop.Clone()
		out.Desktop = &d
	}
	if ov.AgentsAllowed != nil {
		kinds := cloneStrings(*ov.AgentsAllowed)
		if kinds == nil {
			kinds = []string{}
		}
		out.AgentsAllowed = &kinds
	}
	if ov.AgentsOtherModels != nil {
		kinds := cloneStrings(*ov.AgentsOtherModels)
		if kinds == nil {
			kinds = []string{}
		}
		out.AgentsOtherModels = &kinds
	}
	if ov.ModulesEnabled != nil {
		keys := cloneStrings(*ov.ModulesEnabled)
		if keys == nil {
			keys = []string{}
		}
		out.ModulesEnabled = &keys
	}
	if len(ov.Webhooks) > 0 {
		out.Webhooks = make(map[string]WebhookOverride, len(ov.Webhooks))
		for name, w := range ov.Webhooks {
			w.Events = append([]string(nil), w.Events...)
			w.Projects = append([]string(nil), w.Projects...)
			out.Webhooks[name] = w
		}
	}
	return out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Has reports whether key currently has an override.
func (ov Overrides) Has(key string) bool {
	switch key {
	case KeyQueueMaxConcurrent:
		return ov.MaxConcurrent != nil
	case KeyQueueMaxPerRepo:
		return ov.MaxPerRepo != nil
	case KeyGitWorktrees:
		return ov.Worktrees != nil
	case KeyNetworkOffline:
		return ov.NetworkOffline != nil
	case KeyPricingRefresh:
		return ov.PricingRefresh != nil
	case KeyUpdatesCheck:
		return ov.UpdatesCheck != nil
	case KeyUINotifications:
		return ov.Notifications != nil
	case KeyRetentionDays:
		return ov.RetentionDays != nil
	case KeyTrimToolOutputDays:
		return ov.TrimToolOutputDays != nil
	case KeyRuntimeBackend:
		return ov.RuntimeBackend != nil
	case KeyAgentsAllowed:
		return ov.AgentsAllowed != nil
	case KeyAgentsOtherModels:
		return ov.AgentsOtherModels != nil
	case KeyQuietHours:
		return ov.QuietHours != nil
	case KeyPublicURL:
		return ov.PublicURL != nil
	case KeyDesktop:
		return ov.Desktop != nil
	case KeyModulesEnabled:
		return ov.ModulesEnabled != nil
	case KeyAuthRequire:
		return ov.AuthRequire != nil
	case KeyAuthOIDC:
		return ov.AuthOIDC != nil
	case KeyVoice:
		return ov.Voice != nil
	}
	if name, ok := WebhookNameFromKey(key); ok {
		_, has := ov.Webhooks[name]
		return has
	}
	return false
}

// Clear drops the override for key. KeyWebhooks clears every destination.
func (ov *Overrides) Clear(key string) error {
	switch key {
	case KeyQueueMaxConcurrent:
		ov.MaxConcurrent = nil
	case KeyQueueMaxPerRepo:
		ov.MaxPerRepo = nil
	case KeyGitWorktrees:
		ov.Worktrees = nil
	case KeyNetworkOffline:
		ov.NetworkOffline = nil
	case KeyPricingRefresh:
		ov.PricingRefresh = nil
	case KeyUpdatesCheck:
		ov.UpdatesCheck = nil
	case KeyUINotifications:
		ov.Notifications = nil
	case KeyRetentionDays:
		ov.RetentionDays = nil
	case KeyTrimToolOutputDays:
		ov.TrimToolOutputDays = nil
	case KeyRuntimeBackend:
		ov.RuntimeBackend = nil
	case KeyAgentsAllowed:
		ov.AgentsAllowed = nil
	case KeyAgentsOtherModels:
		ov.AgentsOtherModels = nil
	case KeyQuietHours:
		ov.QuietHours = nil
	case KeyPublicURL:
		ov.PublicURL = nil
	case KeyDesktop:
		ov.Desktop = nil
	case KeyModulesEnabled:
		ov.ModulesEnabled = nil
	case KeyAuthRequire:
		ov.AuthRequire = nil
	case KeyAuthOIDC:
		ov.AuthOIDC = nil
	case KeyVoice:
		ov.Voice = nil
	case KeyWebhooks:
		ov.Webhooks = nil
	default:
		name, ok := WebhookNameFromKey(key)
		if !ok {
			return fmt.Errorf("%w %q", ErrUnknownSetting, key)
		}
		delete(ov.Webhooks, name)
	}
	return nil
}

// Keys lists every key with an override: scalar keys in display order, the
// list keys, then destinations by name.
func (ov Overrides) Keys() []string {
	keys := make([]string, 0, 10+len(ov.Webhooks))
	for _, key := range append(append(append(ScalarSettingKeys(), StringSettingKeys()...), ListSettingKeys()...), ObjectSettingKeys()...) {
		if ov.Has(key) {
			keys = append(keys, key)
		}
	}
	names := make([]string, 0, len(ov.Webhooks))
	for name := range ov.Webhooks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		keys = append(keys, WebhookSettingKey(name))
	}
	return keys
}

// Encode returns the stored JSON value of key's override.
func (ov Overrides) Encode(key string) ([]byte, error) {
	var v any
	switch key {
	case KeyQueueMaxConcurrent:
		v = ov.MaxConcurrent
	case KeyQueueMaxPerRepo:
		v = ov.MaxPerRepo
	case KeyGitWorktrees:
		v = ov.Worktrees
	case KeyNetworkOffline:
		v = ov.NetworkOffline
	case KeyPricingRefresh:
		v = ov.PricingRefresh
	case KeyUpdatesCheck:
		v = ov.UpdatesCheck
	case KeyUINotifications:
		v = ov.Notifications
	case KeyRetentionDays:
		v = ov.RetentionDays
	case KeyTrimToolOutputDays:
		v = ov.TrimToolOutputDays
	case KeyRuntimeBackend:
		v = ov.RuntimeBackend
	case KeyAgentsAllowed:
		v = ov.AgentsAllowed
	case KeyAgentsOtherModels:
		v = ov.AgentsOtherModels
	case KeyQuietHours:
		v = ov.QuietHours
	case KeyPublicURL:
		v = ov.PublicURL
	case KeyDesktop:
		v = ov.Desktop
	case KeyModulesEnabled:
		v = ov.ModulesEnabled
	case KeyAuthRequire:
		v = ov.AuthRequire
	case KeyAuthOIDC:
		v = ov.AuthOIDC
	case KeyVoice:
		v = ov.Voice
	default:
		name, ok := WebhookNameFromKey(key)
		if !ok {
			return nil, fmt.Errorf("%w %q", ErrUnknownSetting, key)
		}
		w, has := ov.Webhooks[name]
		if !has {
			return nil, fmt.Errorf("no override for %q", key)
		}
		v = w
	}
	return json.Marshal(v)
}

// Decode sets key's override from its stored JSON value. It checks the type
// only; Apply validates the value.
func (ov *Overrides) Decode(key string, raw []byte) error {
	switch key {
	case KeyQueueMaxConcurrent:
		return decodeInto(raw, &ov.MaxConcurrent)
	case KeyQueueMaxPerRepo:
		return decodeInto(raw, &ov.MaxPerRepo)
	case KeyGitWorktrees:
		return decodeInto(raw, &ov.Worktrees)
	case KeyNetworkOffline:
		return decodeInto(raw, &ov.NetworkOffline)
	case KeyPricingRefresh:
		return decodeInto(raw, &ov.PricingRefresh)
	case KeyUpdatesCheck:
		return decodeInto(raw, &ov.UpdatesCheck)
	case KeyUINotifications:
		return decodeInto(raw, &ov.Notifications)
	case KeyRetentionDays:
		return decodeInto(raw, &ov.RetentionDays)
	case KeyTrimToolOutputDays:
		return decodeInto(raw, &ov.TrimToolOutputDays)
	case KeyRuntimeBackend:
		return decodeInto(raw, &ov.RuntimeBackend)
	case KeyAgentsAllowed:
		if err := decodeInto(raw, &ov.AgentsAllowed); err != nil {
			return err
		}
		if *ov.AgentsAllowed == nil {
			*ov.AgentsAllowed = []string{}
		}
		return nil
	case KeyAgentsOtherModels:
		if err := decodeInto(raw, &ov.AgentsOtherModels); err != nil {
			return err
		}
		if *ov.AgentsOtherModels == nil {
			*ov.AgentsOtherModels = []string{}
		}
		return nil
	case KeyQuietHours:
		return decodeInto(raw, &ov.QuietHours)
	case KeyPublicURL:
		return decodeInto(raw, &ov.PublicURL)
	case KeyDesktop:
		return decodeInto(raw, &ov.Desktop)
	case KeyModulesEnabled:
		if err := decodeInto(raw, &ov.ModulesEnabled); err != nil {
			return err
		}
		if *ov.ModulesEnabled == nil {
			*ov.ModulesEnabled = []string{}
		}
		return nil
	case KeyAuthRequire:
		return decodeInto(raw, &ov.AuthRequire)
	case KeyAuthOIDC:
		return decodeInto(raw, &ov.AuthOIDC)
	case KeyVoice:
		return decodeInto(raw, &ov.Voice)
	}
	name, ok := WebhookNameFromKey(key)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownSetting, key)
	}
	var w WebhookOverride
	if err := json.Unmarshal(raw, &w); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if ov.Webhooks == nil {
		ov.Webhooks = make(map[string]WebhookOverride)
	}
	ov.Webhooks[name] = w
	return nil
}

func decodeInto[T any](raw []byte, dst **T) error {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*dst = &v
	return nil
}

// Apply layers the overrides over base, a configuration Load returned, and
// validates the result with the rules Load applies to the file: queue limits
// of at least 1, a retention and a tool output trim of at least 0 days, and
// every destination's name, URL, format and events through
// finalizeNotifications. base is not modified. An error names the setting
// and never echoes a webhook URL.
func (ov Overrides) Apply(base Config) (Config, error) {
	c := base.Clone()
	if ov.MaxConcurrent != nil {
		if err := validateQueueLimit("max_concurrent", *ov.MaxConcurrent); err != nil {
			return base, err
		}
		c.Queue.MaxConcurrent = *ov.MaxConcurrent
	}
	if ov.MaxPerRepo != nil {
		if err := validateQueueLimit("max_per_repo", *ov.MaxPerRepo); err != nil {
			return base, err
		}
		c.Queue.MaxPerRepo = *ov.MaxPerRepo
	}
	if ov.RetentionDays != nil {
		if err := validateRetentionDays(*ov.RetentionDays); err != nil {
			return base, err
		}
		c.Storage.RetentionDays = *ov.RetentionDays
	}
	if ov.TrimToolOutputDays != nil {
		if err := validateTrimToolOutputDays(*ov.TrimToolOutputDays); err != nil {
			return base, err
		}
		c.Storage.TrimToolOutputDays = *ov.TrimToolOutputDays
	}
	if ov.Worktrees != nil {
		c.Git.Worktrees = *ov.Worktrees
	}
	if ov.NetworkOffline != nil {
		if base.Network.Offline && !*ov.NetworkOffline {
			return base, errors.New("offline mode is required by config.toml")
		}
		c.Network.Offline = *ov.NetworkOffline
	}
	if ov.PricingRefresh != nil {
		c.Pricing.Refresh = clonePtr(ov.PricingRefresh)
	}
	if ov.UpdatesCheck != nil {
		c.Updates.Check = *ov.UpdatesCheck
	}
	if ov.Notifications != nil {
		c.UI.Notifications = *ov.Notifications
	}
	if ov.RuntimeBackend != nil {
		c.Runtime.Backend = *ov.RuntimeBackend
	}
	if ov.AgentsAllowed != nil {
		kinds, err := validateAllowedAgents(*ov.AgentsAllowed, base)
		if err != nil {
			return base, err
		}
		c.Agents.Allowed = kinds
	}
	if ov.AgentsOtherModels != nil {
		kinds, err := validateOtherModels(*ov.AgentsOtherModels)
		if err != nil {
			return base, err
		}
		c.Agents.OtherModels = kinds
	}
	if ov.QuietHours != nil {
		c.Notifications.QuietHours = ov.QuietHours.Clone()
	}
	if ov.PublicURL != nil {
		c.Notifications.PublicURL = *ov.PublicURL
	}
	if ov.Desktop != nil {
		c.Notifications.Desktop = ov.Desktop.Clone()
	}
	if ov.ModulesEnabled != nil {
		keys, err := validateModules(*ov.ModulesEnabled)
		if err != nil {
			return base, err
		}
		c.Modules.Enabled = &keys
	}
	if ov.AuthRequire != nil {
		c.Auth.Require = *ov.AuthRequire
	}
	if ov.AuthOIDC != nil {
		c.Auth.OIDC = ov.AuthOIDC.Clone()
	}
	if err := finalizeAuth(&c.Auth); err != nil {
		return base, err
	}
	if ov.Voice != nil {
		v := ov.Voice.Endpoint()
		v.APIKeyFile = c.Voice.APIKeyFile
		if err := finalizeVoice(&v); err != nil {
			return base, err
		}
		c.Voice = v
	}
	if err := applyWebhookOverrides(&c.Notifications, ov.Webhooks); err != nil {
		return base, err
	}
	if err := finalizeNotifications(&c); err != nil {
		return base, err
	}
	if err := finalizeRuntime(&c); err != nil {
		return base, err
	}
	return c, nil
}

// validateAllowedAgents checks an agents.allowed override: every kind is a
// built-in platform, or one config.toml itself lists (a kind herdr knows that
// has no descriptor here), and none is empty, repeated or a custom agent,
// which [[agents.custom]] already allows.
func validateAllowedAgents(kinds []string, base Config) ([]string, error) {
	out := make([]string, 0, len(kinds))
	seen := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		kind = strings.TrimSpace(kind)
		switch {
		case kind == "":
			return nil, fmt.Errorf("config: %s: an agent kind cannot be empty", KeyAgentsAllowed)
		case seen[kind]:
			return nil, fmt.Errorf("config: %s: %q is listed twice", KeyAgentsAllowed, kind)
		}
		if _, custom := base.CustomAgent(kind); custom {
			return nil, fmt.Errorf("config: %s: %q is a custom agent, which [[agents.custom]] already allows", KeyAgentsAllowed, kind)
		}
		if !builtinAgentKinds[kind] && !slices.Contains(base.Agents.Allowed, kind) {
			return nil, fmt.Errorf("config: %s: unknown agent platform %q (choose from %s)",
				KeyAgentsAllowed, kind, strings.Join(BuiltinAgentKinds(), ", "))
		}
		seen[kind] = true
		out = append(out, kind)
	}
	return out, nil
}

// otherModelKinds are the agent platforms that can run another
// subscription's models, in display order.
var otherModelKinds = []string{"claude", "codex"}

// validateOtherModels checks an [agents] other_models list and returns it in
// display order without repeats.
func validateOtherModels(kinds []string) ([]string, error) {
	for _, kind := range kinds {
		if !slices.Contains(otherModelKinds, strings.TrimSpace(kind)) {
			return nil, fmt.Errorf("config: %s: %q cannot run another subscription's models (choose from %s)",
				KeyAgentsOtherModels, kind, strings.Join(otherModelKinds, ", "))
		}
	}
	out := []string{}
	for _, kind := range otherModelKinds {
		if slices.ContainsFunc(kinds, func(k string) bool { return strings.TrimSpace(k) == kind }) {
			out = append(out, kind)
		}
	}
	return out, nil
}

// SameAgentKinds reports whether two allowed lists name the same kinds, in
// any order.
func SameAgentKinds(a, b []string) bool {
	a, b = cleanAgentKinds(a), cleanAgentKinds(b)
	if len(a) != len(b) {
		return false
	}
	for _, kind := range a {
		if !slices.Contains(b, kind) {
			return false
		}
	}
	return true
}

// validateModules checks a [modules] enabled list: every entry names a
// module. It returns the list in catalogue order without repeats.
func validateModules(keys []string) ([]string, error) {
	out, unknown, ok := modules.Normalize(keys)
	if !ok {
		return nil, fmt.Errorf("config: %s: unknown module %q (choose from %s)",
			KeyModulesEnabled, unknown, strings.Join(modules.Keys(), ", "))
	}
	return out, nil
}

// SameModules reports whether two module lists name the same modules, in
// any order. Unknown keys are ignored.
func SameModules(a, b []string) bool {
	return slices.Equal(modules.NewSet(a).Keys(), modules.NewSet(b).Keys())
}

// tomlStrings renders a TOML array of basic strings.
func tomlStrings(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = strconv.Quote(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// applyWebhookOverrides replaces or hides the file's destinations and adds the
// database-only ones after them, by name. The legacy webhook_url destination
// keeps its place and its legacy flag when it is overridden.
func applyWebhookOverrides(n *NotificationsConfig, overrides map[string]WebhookOverride) error {
	if len(overrides) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(overrides))
	if n.WebhookEnabled() {
		if w, ok := overrides[LegacyWebhookName]; ok {
			seen[LegacyWebhookName] = true
			switch {
			case w.Removed:
				n.WebhookURL = ""
			case strings.TrimSpace(w.URL) == "":
				// An empty webhook_url would drop the destination silently.
				return fmt.Errorf("config: notifications.webhooks (%s): url is required", LegacyWebhookName)
			default:
				n.WebhookURL = w.URL
				n.WebhookFormat = w.Format
				n.WebhookEvents = append([]string(nil), w.Events...)
				n.SetDefaultRouting(w.Projects, w.Digest, w.IgnoreQuietHours)
			}
		}
	}
	kept := make([]WebhookDestination, 0, len(n.Webhooks)+len(overrides))
	for _, d := range n.Webhooks {
		w, ok := overrides[d.Name]
		if !ok {
			kept = append(kept, d)
			continue
		}
		seen[d.Name] = true
		if w.Removed {
			continue
		}
		d.URL, d.Format, d.Events = w.URL, w.Format, append([]string(nil), w.Events...)
		d.Projects, d.Digest, d.IgnoreQuietHours = append([]string(nil), w.Projects...), w.Digest, w.IgnoreQuietHours
		kept = append(kept, d)
	}
	names := make([]string, 0, len(overrides))
	for name, w := range overrides {
		// A tombstone whose file destination is gone hides nothing.
		if !seen[name] && !w.Removed {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		w := overrides[name]
		if strings.TrimSpace(w.URL) == "" {
			return fmt.Errorf("config: notifications.webhooks (%s): url is required", name)
		}
		kept = append(kept, WebhookDestination{
			Name: name, URL: w.URL, Format: w.Format, Events: append([]string(nil), w.Events...),
			Projects: append([]string(nil), w.Projects...), Digest: w.Digest, IgnoreQuietHours: w.IgnoreQuietHours,
		})
	}
	n.Webhooks = kept
	return nil
}

// Clone returns a deep copy of the configuration's slices, so an override
// layer never writes through to a snapshot another goroutine is reading.
func (c Config) Clone() Config {
	out := c
	out.Server.AllowedOrigins = cloneStrings(c.Server.AllowedOrigins)
	out.Server.AllowedHosts = cloneStrings(c.Server.AllowedHosts)
	out.Pricing.Refresh = clonePtr(c.Pricing.Refresh)
	out.Agents.Allowed = cloneStrings(c.Agents.Allowed)
	out.Agents.OtherModels = cloneStrings(c.Agents.OtherModels)
	out.Agents.Learnings = clonePtr(c.Agents.Learnings)
	out.Agents.Subtasks = clonePtr(c.Agents.Subtasks)
	if c.Agents.Custom != nil {
		out.Agents.Custom = make([]CustomAgent, len(c.Agents.Custom))
		for i, ca := range c.Agents.Custom {
			preset, adapterFile, transcripts := ca.Preset, ca.AdapterFile, ca.Transcripts
			cloned := ca.rawAdapterSpec().Clone()
			ca.applyAdapterSpec(cloned)
			ca.Preset = preset
			ca.AdapterFile = adapterFile
			ca.Transcripts = transcripts
			out.Agents.Custom[i] = ca
		}
	}
	out.Notifications.WebhookEvents = cloneStrings(c.Notifications.WebhookEvents)
	if c.Notifications.Webhooks != nil {
		out.Notifications.Webhooks = make([]WebhookDestination, len(c.Notifications.Webhooks))
		for i, d := range c.Notifications.Webhooks {
			d.Events = cloneStrings(d.Events)
			d.Projects = cloneStrings(d.Projects)
			out.Notifications.Webhooks[i] = d
		}
	}
	out.Notifications.QuietHours.AllDay = cloneStrings(c.Notifications.QuietHours.AllDay)
	out.Notifications.Desktop.Projects = cloneStrings(c.Notifications.Desktop.Projects)
	out.Notifications.defaultRouting.Projects = cloneStrings(c.Notifications.defaultRouting.Projects)
	out.Auth.OIDC = c.Auth.OIDC.Clone()
	return out
}

// cloneStrings copies a slice, keeping nil and empty apart.
func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append(make([]string, 0, len(in)), in...)
}
