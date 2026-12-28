package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/speech"
)

// Dictation in the Agent chat: the browser records, the person stops, and the
// recording passes through here to the [voice] endpoint and back as text for
// their composer. Nothing is stored, logged or put on the timeline: the audio
// lives in memory for one request, and the text goes only to the person who
// spoke it. Sending it to the Agent is a separate step they take.

const (
	// voiceTimeout bounds one transcription, the endpoint's work included.
	voiceTimeout = 2 * time.Minute
	// voiceSlots is how many transcriptions run at once: a local engine
	// shares this machine's CPU with the agents.
	voiceSlots = 2
	// MaxVoiceBytes is the largest recording body accepted.
	MaxVoiceBytes = speech.MaxAudioBytes
)

var (
	// ErrVoiceOff is dictation without a [voice] endpoint.
	ErrVoiceOff = errors.New("dictation is off: an admin turns it on under Settings › Server")
	// ErrVoiceMoved is a recording for another destination than the current
	// one: the endpoint changed after the person agreed to it. Nothing was
	// sent on.
	ErrVoiceMoved = errors.New("dictation now goes to another endpoint than this browser agreed to, so the recording was not sent; reload the page, then record again")
	// ErrVoiceBusy is a transcription refused while voiceSlots are taken.
	ErrVoiceBusy = errors.New("other recordings are being turned into text; try again in a moment")
	// ErrVoiceFailed is an endpoint that could not turn the recording into
	// text. The message says why, never what was said.
	ErrVoiceFailed = speech.ErrFailed
)

// voiceState is the orchestrator's dictation state; the zero value is ready.
type voiceState struct {
	mu     sync.Mutex
	busy   int
	client *http.Client
}

// VoiceDestination is where audio goes, as the consent dialog names it. The
// browser keeps the one a person agreed to and sends it with each recording.
type VoiceDestination struct {
	// Provider names the destination: the admin's label, else Host.
	Provider string `json:"provider,omitempty"`
	// Host is the endpoint's host and port, without path, query or
	// credentials.
	Host string `json:"host,omitempty"`
	// Local is true when the endpoint is on this machine (a loopback
	// address), so audio does not leave it.
	Local bool `json:"local"`
}

// VoiceStatus is what the composer needs to offer dictation and to say where
// audio goes before a person's first recording.
type VoiceStatus struct {
	// Enabled is true when an admin configured an endpoint.
	Enabled bool `json:"enabled"`
	// Available is false while offline mode holds an endpoint on another
	// machine.
	Available bool `json:"available"`
	VoiceDestination
	// MaxSeconds is the longest recording accepted.
	MaxSeconds int `json:"max_seconds"`
}

// Transcript is a recording's text, for the speaker's composer only.
type Transcript struct {
	Text string `json:"text"`
}

// VoiceStatus reports whether dictation is on and where audio goes.
func (o *Orchestrator) VoiceStatus() VoiceStatus {
	status := VoiceStatus{MaxSeconds: speech.MaxSeconds}
	v := o.conf().Voice
	u, ok := voiceURL(v)
	if !ok {
		return status
	}
	status.Enabled = true
	status.VoiceDestination = voiceDestination(v, u)
	status.Available = status.Local || !o.Offline()
	return status
}

// voiceDestination names the endpoint u of v.
func voiceDestination(v config.VoiceConfig, u *url.URL) VoiceDestination {
	d := VoiceDestination{Provider: v.Provider, Host: u.Host, Local: config.IsLoopbackHost(u.Hostname())}
	if d.Provider == "" {
		d.Provider = u.Host
	}
	return d
}

// voiceURL is the configured endpoint, parsed; false when dictation is off.
func voiceURL(v config.VoiceConfig) (*url.URL, bool) {
	if v.TranscribeURL == "" {
		return nil, false
	}
	u, err := url.Parse(v.TranscribeURL)
	if err != nil || u.Host == "" {
		return nil, false
	}
	return u, true
}

// Transcribe turns one recording (16 kHz mono 16-bit PCM WAV) into text.
// agreed is the destination the speaker's browser holds consent for: any
// other than the current one is refused with ErrVoiceMoved before a request
// goes out, since the endpoint changes live and a browser may not have heard
// of it. An endpoint on another machine is refused in offline mode; one on
// this machine works offline too.
func (o *Orchestrator) Transcribe(ctx context.Context, agreed VoiceDestination, wav []byte) (Transcript, error) {
	// One snapshot: the endpoint compared is the endpoint sent to.
	v := o.conf().Voice
	u, ok := voiceURL(v)
	if !ok {
		return Transcript{}, ErrVoiceOff
	}
	current := voiceDestination(v, u)
	if agreed != current {
		return Transcript{}, ErrVoiceMoved
	}
	if !current.Local && o.Offline() {
		return Transcript{}, ErrOffline
	}
	length, err := speech.CheckWAV(wav)
	switch {
	case errors.Is(err, speech.ErrTooLong):
		return Transcript{}, fmt.Errorf("%w: %v", ErrPayloadTooLarge, err)
	case err != nil:
		return Transcript{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	case length < 200*time.Millisecond:
		return Transcript{}, nil
	}
	key, err := o.voiceKeyFor(ctx, u, v)
	if err != nil {
		return Transcript{}, err
	}
	client, release, err := o.voiceSlot()
	if err != nil {
		return Transcript{}, err
	}
	defer release()
	started := time.Now()
	text, err := speech.Transcribe(ctx, client, speech.Endpoint{
		URL: v.TranscribeURL, Model: v.Model, Language: v.Language, Key: key,
	}, wav)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("voice: transcription failed", "host", u.Host, "seconds", length.Seconds(), "err", err)
		}
		return Transcript{}, err
	}
	o.log.Debug("voice: transcribed", "host", u.Host, "seconds", length.Seconds(), "took", time.Since(started).Round(time.Millisecond))
	return Transcript{Text: text}, nil
}

// voiceSlot takes one of voiceSlots, or refuses with ErrVoiceBusy.
func (o *Orchestrator) voiceSlot() (*http.Client, func(), error) {
	o.voice.mu.Lock()
	defer o.voice.mu.Unlock()
	if o.voice.busy >= voiceSlots {
		return nil, nil, ErrVoiceBusy
	}
	if o.voice.client == nil {
		o.voice.client = speech.NewClient(voiceTimeout)
	}
	o.voice.busy++
	var once sync.Once
	return o.voice.client, func() {
		once.Do(func() {
			o.voice.mu.Lock()
			o.voice.busy--
			o.voice.mu.Unlock()
		})
	}, nil
}

// voiceKeyFile reads a hosted endpoint's key from [voice] api_key_file ("" sends none). The
// file is read for each recording, so a replaced key applies at once.
func voiceKeyFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", &speech.Failure{Reason: "the key file in [voice] api_key_file cannot be read"}
	}
	key := strings.TrimSpace(string(raw))
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return "", &speech.Failure{Reason: "the key file in [voice] api_key_file must hold one key on one line"}
	}
	return key, nil
}
