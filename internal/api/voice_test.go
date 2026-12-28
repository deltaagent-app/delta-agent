package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// testRecording is seconds of silence as 16 kHz mono 16-bit PCM WAV.
func testRecording(seconds float64) []byte {
	data := int(seconds*16000) * 2
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+data))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(16000), uint32(32000), uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(data))
	b.Write(make([]byte, data))
	return b.Bytes()
}

// postRecording reads where dictation goes and sends body as a recording
// agreed to there, as a composer does. It returns the status and body.
func postRecording(t *testing.T, p *person, contentType string, body []byte) (int, string) {
	t.Helper()
	var status orchestrator.VoiceStatus
	if code, raw := p.do(http.MethodGet, "/api/voice", nil, &status); code != 200 {
		t.Fatalf("GET /api/voice = %d %s", code, raw)
	}
	return postAgreedRecording(t, p, agreedTo(status), contentType, body)
}

// agreedTo is the query a browser sends after consent to status.
func agreedTo(status orchestrator.VoiceStatus) url.Values {
	return url.Values{
		"provider": {status.Provider}, "host": {status.Host}, "local": {strconv.FormatBool(status.Local)},
	}
}

// postAgreedRecording sends body as a recording agreed to go to agreed.
func postAgreedRecording(t *testing.T, p *person, agreed url.Values, contentType string, body []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, p.base+"/api/voice/transcriptions?"+agreed.Encode(), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestVoiceOffByDefault(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, nil)
	p := newPerson(t, srv.URL)
	var status orchestrator.VoiceStatus
	if code, raw := p.do("GET", "/api/voice", nil, &status); code != 200 || status.Enabled || status.Available {
		t.Fatalf("GET /api/voice = %d %s", code, raw)
	}
	if code, raw := postRecording(t, p, "audio/wav", testRecording(1)); code != http.StatusConflict || !strings.Contains(raw, "voice_off") {
		t.Fatalf("POST without an endpoint = %d %s", code, raw)
	}
}

func TestVoiceTranscribesThroughALocalEndpoint(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"model not loaded"}`)
			return
		}
		if r.FormValue("language") != "nl" || r.FormValue("model") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("request fields: language %q model %q auth %q", r.FormValue("language"), r.FormValue("model"), r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"text":" Plan het voorjaar. "}`)
	}))
	defer engine.Close()
	srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Voice = config.VoiceConfig{TranscribeURL: engine.URL + "/v1/audio/transcriptions", Provider: "whisper.cpp here", Language: "nl"}
	})
	p := newPerson(t, srv.URL)

	var status orchestrator.VoiceStatus
	p.do("GET", "/api/voice", nil, &status)
	host := strings.TrimPrefix(engine.URL, "http://")
	if !status.Enabled || !status.Available || !status.Local || status.Host != host || status.Provider != "whisper.cpp here" || status.MaxSeconds != 180 {
		t.Fatalf("status = %+v", status)
	}

	code, raw := postRecording(t, p, "audio/wav", testRecording(1.5))
	var out orchestrator.Transcript
	if code != 200 || json.Unmarshal([]byte(raw), &out) != nil || out.Text != "Plan het voorjaar." {
		t.Fatalf("transcribe = %d %s", code, raw)
	}
	// Too short to hold speech: no request.
	before := calls.Load()
	if code, raw := postRecording(t, p, "audio/wav", testRecording(0.1)); code != 200 || !strings.Contains(raw, `"text":""`) || calls.Load() != before {
		t.Fatalf("short recording = %d %s (calls %d→%d)", code, raw, before, calls.Load())
	}
	if code, raw := postRecording(t, p, "audio/webm", []byte("webm")); code != http.StatusUnsupportedMediaType {
		t.Fatalf("webm = %d %s", code, raw)
	}
	if code, raw := postRecording(t, p, "audio/wav", []byte(strings.Repeat("x", 100))); code != http.StatusBadRequest || !strings.Contains(raw, "16 kHz mono") {
		t.Fatalf("not a WAV = %d %s", code, raw)
	}
	if code, raw := postRecording(t, p, "audio/wav", testRecording(181)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too long = %d %.200s", code, raw)
	}
	fail.Store(true)
	if code, raw := postRecording(t, p, "audio/wav", testRecording(1)); code != http.StatusBadGateway || !strings.Contains(raw, "voice_failed") || !strings.Contains(raw, "model not loaded") {
		t.Fatalf("engine failure = %d %s", code, raw)
	}
}

func TestVoiceOfflineKeepsAudioOnThisMachine(t *testing.T) {
	var calls atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"text":"local"}`)
	}))
	defer engine.Close()
	for _, tc := range []struct {
		name, url string
		local     bool
	}{
		{"loopback", engine.URL, true},
		{"hosted", "https://speech.example.test/v1/audio/transcriptions", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
				c.Voice = config.VoiceConfig{TranscribeURL: tc.url}
				c.Network.Offline = true
			})
			p := newPerson(t, srv.URL)
			var status orchestrator.VoiceStatus
			p.do("GET", "/api/voice", nil, &status)
			if !status.Enabled || status.Local != tc.local || status.Available != tc.local {
				t.Fatalf("status = %+v", status)
			}
			if status.Provider != status.Host || strings.Contains(status.Host, "/") {
				t.Fatalf("provider and host: %+v", status)
			}
			code, raw := postRecording(t, p, "audio/wav", testRecording(1))
			if tc.local && (code != 200 || !strings.Contains(raw, "local")) {
				t.Fatalf("offline loopback = %d %s", code, raw)
			}
			if !tc.local && (code != http.StatusConflict || !strings.Contains(raw, "network_offline")) {
				t.Fatalf("offline hosted = %d %s", code, raw)
			}
		})
	}
	if calls.Load() != 1 {
		t.Fatalf("engine calls = %d, want only the loopback one", calls.Load())
	}
}

// TestVoiceRefusesARecordingForAnotherDestination: an admin changes the
// endpoint after a person agreed to the old one, and their browser missed
// it. The recording is refused, and neither endpoint receives it.
func TestVoiceRefusesARecordingForAnotherDestination(t *testing.T) {
	before, after := newFakeEngine(t, ""), newFakeEngine(t, "")
	srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Voice = config.VoiceConfig{TranscribeURL: before.URL + "/v1/audio/transcriptions", Provider: "whisper.cpp here"}
	})
	p := newPerson(t, srv.URL)
	status := func() (s orchestrator.VoiceStatus) {
		t.Helper()
		if code, raw := p.do(http.MethodGet, "/api/voice", nil, &s); code != 200 {
			t.Fatalf("GET /api/voice = %d %s", code, raw)
		}
		return s
	}
	change := func(patch map[string]any) {
		t.Helper()
		if code, raw := p.do(http.MethodPatch, "/api/admin/voice", patch, nil); code != 200 {
			t.Fatalf("PATCH %v = %d %s", patch, code, raw)
		}
	}
	refused := func(why string, agreed url.Values) {
		t.Helper()
		code, raw := postAgreedRecording(t, p, agreed, "audio/wav", testRecording(1))
		if code != http.StatusConflict || !strings.Contains(raw, `"voice_moved"`) {
			t.Fatalf("%s = %d %s, want 409 voice_moved", why, code, raw)
		}
		if before.calls() != 0 || after.calls() != 0 {
			t.Fatalf("%s: the endpoints got %d and %d requests, want none", why, before.calls(), after.calls())
		}
	}

	agreed := agreedTo(status())
	change(map[string]any{"transcribe_url": after.URL + "/v1/audio/transcriptions"})
	refused("another host", agreed)
	refused("no destination", nil)

	// The dialog names the provider too, so a new name is asked about again.
	agreed = agreedTo(status())
	change(map[string]any{"provider": "Hosted speech behind a gateway"})
	refused("another provider at the same host", agreed)

	agreed = agreedTo(status())
	agreed.Set("local", "false")
	refused("another machine", agreed)

	// Agreeing to where it goes now sends the recording there.
	if code, raw := postAgreedRecording(t, p, agreedTo(status()), "audio/wav", testRecording(1)); code != 200 || before.calls() != 0 || after.calls() != 1 {
		t.Fatalf("after agreeing = %d %s (calls %d and %d)", code, raw, before.calls(), after.calls())
	}
	// Dictation turned off says so, whatever was agreed to.
	agreed = agreedTo(status())
	change(map[string]any{"transcribe_url": ""})
	if code, raw := postAgreedRecording(t, p, agreed, "audio/wav", testRecording(1)); code != http.StatusConflict || !strings.Contains(raw, "voice_off") {
		t.Fatalf("turned off = %d %s", code, raw)
	}
}
