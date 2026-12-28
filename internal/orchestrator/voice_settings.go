package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/speech"
	"deltaagent.app/delta-agent/internal/store"
)

// Dictation's settings (Settings › Server › Dictation). The endpoint's four
// fields are a live override of [voice] (config.KeyVoice). A hosted key is
// sealed in auth_secret together with the origin of the endpoint it was set
// for, and is sent only there: changing the endpoint to another host never
// hands the old provider's key to the new one. [voice] api_key_file keeps
// working for a config that has one, when Settings holds no key for the
// endpoint. A test sends one second of silence, so no one's words leave
// the machine, and reports what came back without the URL or the key.

const (
	voiceKeyName = "voice_api_key"
	// maxVoiceKey bounds a hosted key.
	maxVoiceKey = 4 << 10
	// voiceTestTimeout bounds one test, the endpoint's work included.
	voiceTestTimeout = 30 * time.Second
	// voiceTestLength is how much silence a test sends.
	voiceTestLength = time.Second
)

// What a recording carries for a key (VoiceKeyState.Sends).
const (
	VoiceKeySealed = "sealed"
	VoiceKeyFile   = "file"
	VoiceKeyNone   = "none"
)

// voiceKeyRecord is the sealed value: the key and where it may go.
type voiceKeyRecord struct {
	Key    string `json:"key"`
	Origin string `json:"origin"`
}

// voiceOrigin is the scheme and host a key is bound to.
func voiceOrigin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// VoiceKeyState says whether a hosted key is held and where it goes, never
// its value.
type VoiceKeyState struct {
	// Set reports that Settings holds a sealed key.
	Set bool `json:"set"`
	// Host is the endpoint host the sealed key was set for, the only one
	// it is sent to. Empty while the key cannot be opened.
	Host string `json:"host,omitempty"`
	// OtherEndpoint reports that the sealed key was set for another
	// endpoint than the current one, so recordings go without it.
	OtherEndpoint bool `json:"other_endpoint"`
	// Locked reports that the secrets key is locked, so the sealed key
	// cannot be read until it opens.
	Locked bool `json:"locked"`
	// Unreadable reports a key sealed with another secrets key: set it
	// again.
	Unreadable bool `json:"unreadable"`
	// File reports that config.toml names an api_key_file, sent when
	// Settings holds no key for the endpoint.
	File bool `json:"file"`
	// Sends is what a recording carries now: "sealed", "file" or "none".
	Sends     string     `json:"sends"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// VoiceSettings is the admin's view of dictation.
type VoiceSettings struct {
	// Endpoint is [voice] without api_key_file, from config.toml or
	// Settings.
	Endpoint SettingValue[config.VoiceConfig] `json:"endpoint"`
	Key      VoiceKeyState                    `json:"key"`
	// Status is what the composer sees.
	Status VoiceStatus `json:"status"`
}

// UpdateVoiceSettingsInput changes the endpoint. An omitted field keeps
// its current value; an empty transcribe_url turns dictation off.
type UpdateVoiceSettingsInput struct {
	TranscribeURL *string `json:"transcribe_url"`
	Provider      *string `json:"provider"`
	Model         *string `json:"model"`
	Language      *string `json:"language"`
}

// VoiceTest is what sending a second of silence to the endpoint found. It
// never holds the endpoint's URL or key.
type VoiceTest struct {
	// OK reports that the endpoint answered with a transcript.
	OK bool `json:"ok"`
	// Sent reports that the silence was sent; false when the key could not
	// be read first.
	Sent bool `json:"sent"`
	// Reached reports that the endpoint answered, whatever it answered.
	Reached bool `json:"reached"`
	// Status is the endpoint's HTTP status when it refused.
	Status int `json:"status,omitempty"`
	// Error says why the test failed.
	Error string `json:"error,omitempty"`
	// Local reports an endpoint on this machine: the silence stayed here.
	Local bool `json:"local"`
	// KeyUnchecked reports that the sealed key could not be opened (the
	// secrets key is locked or was replaced), so the test went without it
	// and could not tell whether the endpoint accepts it.
	KeyUnchecked bool  `json:"key_unchecked,omitempty"`
	TookMS       int64 `json:"took_ms"`
}

// openVoiceKey returns the sealed key and its row; nil, nil, nil when none
// is held.
func (o *Orchestrator) openVoiceKey(ctx context.Context) (*voiceKeyRecord, *store.AuthSecret, error) {
	if o.st == nil {
		return nil, nil, nil
	}
	row, err := o.st.GetAuthSecret(ctx, voiceKeyName)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	box, err := o.sealer()
	if err != nil {
		return nil, row, err
	}
	plain, err := box.Open(row.Sealed)
	if err != nil {
		return nil, row, fmt.Errorf("%w: the dictation key was sealed with another key; set it again under Settings › Server", ErrSecretUnreadable)
	}
	var rec voiceKeyRecord
	if err := json.Unmarshal([]byte(plain), &rec); err != nil || rec.Key == "" {
		return nil, row, fmt.Errorf("%w: the dictation key cannot be read; set it again under Settings › Server", ErrSecretUnreadable)
	}
	return &rec, row, nil
}

// voiceKeyFor is the key a recording to u carries: the sealed key when it
// was set for u's origin, else api_key_file's, else none.
func (o *Orchestrator) voiceKeyFor(ctx context.Context, u *url.URL, v config.VoiceConfig) (string, error) {
	rec, _, err := o.openVoiceKey(ctx)
	if err != nil {
		return "", err
	}
	if rec != nil && rec.Origin == voiceOrigin(u) {
		return rec.Key, nil
	}
	return voiceKeyFile(v.APIKeyFile)
}

func (o *Orchestrator) voiceKeyState(ctx context.Context, v config.VoiceConfig) VoiceKeyState {
	state := VoiceKeyState{File: v.APIKeyFile != "", Sends: VoiceKeyNone}
	rec, row, err := o.openVoiceKey(ctx)
	if row != nil {
		at := row.UpdatedAt
		state.Set, state.UpdatedAt = true, &at
	}
	switch {
	case errors.Is(err, ErrSecretsLocked):
		state.Locked = true
	case err != nil && row != nil:
		state.Unreadable = true
	case rec != nil:
		if ku, perr := url.Parse(rec.Origin); perr == nil {
			state.Host = ku.Host
		}
		u, ok := voiceURL(v)
		state.OtherEndpoint = !ok || rec.Origin != voiceOrigin(u)
	}
	switch {
	case state.Set && !state.OtherEndpoint && !state.Unreadable:
		state.Sends = VoiceKeySealed
	case state.File:
		state.Sends = VoiceKeyFile
	}
	return state
}

// VoiceSettings returns dictation's endpoint, key state and status.
func (o *Orchestrator) VoiceSettings(ctx context.Context) VoiceSettings {
	s := o.settingsSnapshot()
	cfg := o.conf()
	src, at := s.source(config.KeyVoice)
	return VoiceSettings{
		Endpoint: SettingValue[config.VoiceConfig]{
			Value: cfg.Voice.Endpoint(), FileValue: s.file.Voice.Endpoint(), Source: src, UpdatedAt: at,
		},
		Key:    o.voiceKeyState(ctx, cfg.Voice),
		Status: o.VoiceStatus(),
	}
}

// UpdateVoiceSettings stores the endpoint as the live setting voice. A value
// equal to config.toml's drops the override.
func (o *Orchestrator) UpdateVoiceSettings(ctx context.Context, in UpdateVoiceSettingsInput) (*VoiceSettings, error) {
	if in.TranscribeURL == nil && in.Provider == nil && in.Model == nil && in.Language == nil {
		return nil, fmt.Errorf("%w: give transcribe_url, provider, model or language", ErrInvalid)
	}
	_, err := o.changeSettings(ctx, "set", func(next *config.Overrides, file config.Config, current *config.Config) error {
		v := current.Voice.Endpoint()
		for _, f := range []struct {
			in  *string
			dst *string
		}{{in.TranscribeURL, &v.TranscribeURL}, {in.Provider, &v.Provider}, {in.Model, &v.Model}, {in.Language, &v.Language}} {
			if f.in != nil {
				*f.dst = *f.in
			}
		}
		v, err := config.NormalizeVoice(v)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if v == file.Voice.Endpoint() {
			next.Voice = nil
		} else {
			next.Voice = &v
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	view := o.VoiceSettings(ctx)
	return &view, nil
}

// SetVoiceKey seals a hosted endpoint's key for the current endpoint's
// origin, replacing any key held.
func (o *Orchestrator) SetVoiceKey(ctx context.Context, key string) (*VoiceSettings, error) {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > maxVoiceKey || strings.IndexFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, fmt.Errorf("%w: the key is 1 to %d bytes on one line without spaces; DELETE removes it", ErrInvalid, maxVoiceKey)
	}
	u, ok := voiceURL(o.conf().Voice)
	if !ok {
		return nil, fmt.Errorf("%w: set the endpoint first: a key is kept for the endpoint it was set for", ErrConflict)
	}
	box, err := o.sealer()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(voiceKeyRecord{Key: key, Origin: voiceOrigin(u)})
	if err != nil {
		return nil, err
	}
	sealed, err := box.Seal(string(raw))
	if err != nil {
		return nil, err
	}
	if err := o.st.SetAuthSecret(ctx, voiceKeyName, sealed); err != nil {
		return nil, err
	}
	o.timeline(ctx, "", "", "voice.key_set", map[string]any{"host": u.Host, "key_id": box.KeyID()})
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	view := o.VoiceSettings(ctx)
	return &view, nil
}

// DeleteVoiceKey removes the sealed key; api_key_file, when set, applies
// again.
func (o *Orchestrator) DeleteVoiceKey(ctx context.Context) (*VoiceSettings, error) {
	if err := o.st.DeleteAuthSecret(ctx, voiceKeyName); err != nil {
		return nil, err
	}
	o.timeline(ctx, "", "", "voice.key_removed", nil)
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	view := o.VoiceSettings(ctx)
	return &view, nil
}

// TestVoice sends a second of silence to the configured endpoint with the
// key a recording would carry. Like a recording, a test of an endpoint on
// another machine is refused in offline mode.
func (o *Orchestrator) TestVoice(ctx context.Context) (*VoiceTest, error) {
	v := o.conf().Voice
	u, ok := voiceURL(v)
	if !ok {
		return nil, ErrVoiceOff
	}
	local := config.IsLoopbackHost(u.Hostname())
	if !local && o.Offline() {
		return nil, ErrOffline
	}
	key, err := o.voiceKeyFor(ctx, u, v)
	unchecked := errors.Is(err, ErrSecretsLocked) || errors.Is(err, ErrSecretUnreadable)
	if err != nil && !unchecked {
		return &VoiceTest{Local: local, Error: voiceReason(err)}, nil
	}
	client, release, err := o.voiceSlot()
	if err != nil {
		return nil, err
	}
	defer release()
	tctx, cancel := context.WithTimeout(ctx, voiceTestTimeout)
	defer cancel()
	result := probeVoice(tctx, client, speech.Endpoint{URL: v.TranscribeURL, Model: v.Model, Language: v.Language, Key: key}, local)
	if unchecked {
		result.OK, result.KeyUnchecked = false, true
		if result.Reached {
			result.Status = 0
			result.Error = "the endpoint answered, but the key Settings holds cannot be opened here, so whether the endpoint accepts it was not checked"
		}
	}
	if ctx.Err() == nil {
		o.log.Debug("voice: tested", "host", u.Host, "ok", result.OK, "reached", result.Reached, "status", result.Status)
	}
	return &result, nil
}

// TestVoiceOffline is TestVoice for a command beside the server (delta-agent
// doctor): it reads st and opens the secrets key as the server does on its
// own, with [server] token or with auth off. A key locked under
// token_sha256 or admins' passwords opens only in the server, and the test
// goes without it (VoiceTest.KeyUnchecked).
func TestVoiceOffline(ctx context.Context, cfg config.Config, st *store.Store) (*VoiceTest, error) {
	o := &Orchestrator{st: st, log: slog.New(slog.DiscardHandler)}
	o.cfg.Store(&cfg)
	return o.TestVoice(ctx)
}

// probeVoice sends a second of silence to ep.
func probeVoice(ctx context.Context, client *http.Client, ep speech.Endpoint, local bool) VoiceTest {
	started := time.Now()
	_, err := speech.Transcribe(ctx, client, ep, speech.SilentWAV(voiceTestLength))
	result := VoiceTest{Local: local, Sent: true, TookMS: time.Since(started).Milliseconds()}
	if err == nil {
		result.OK, result.Reached = true, true
		return result
	}
	var f *speech.Failure
	switch {
	case errors.As(err, &f):
		result.Reached, result.Status, result.Error = f.Reached(), f.Status, f.Reason
	case errors.Is(err, context.DeadlineExceeded):
		result.Error = "the endpoint did not answer in time"
	default:
		result.Error = voiceReason(err)
	}
	return result
}

// voiceReason is err as a test reports it: without the sentinel's prefix.
func voiceReason(err error) string {
	var f *speech.Failure
	if errors.As(err, &f) {
		return f.Reason
	}
	return err.Error()
}
