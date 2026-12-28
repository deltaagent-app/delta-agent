package config

import (
	"strings"
	"testing"
)

// TestVoiceOverride: Settings' voice override replaces the endpoint's four
// fields, keeps config.toml's api_key_file, never stores a key file path and
// is checked like [voice] in the file.
func TestVoiceOverride(t *testing.T) {
	base := Defaults()
	base.Voice = VoiceConfig{TranscribeURL: "https://old.example.test/v1", APIKeyFile: "/keys/voice.key"}

	var ov Overrides
	if err := ov.Decode(KeyVoice, []byte(`{"transcribe_url":"https://new.example.test/v1/audio/transcriptions","provider":"New","language":"NL","api_key_file":"/etc/shadow"}`)); err != nil {
		t.Fatal(err)
	}
	if !ov.Has(KeyVoice) || ov.Voice.APIKeyFile != "" {
		t.Fatalf("decoded = %+v", ov.Voice)
	}
	got, err := ov.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Voice.TranscribeURL != "https://new.example.test/v1/audio/transcriptions" || got.Voice.Provider != "New" ||
		got.Voice.Language != "nl" || got.Voice.APIKeyFile != "/keys/voice.key" {
		t.Fatalf("applied = %+v", got.Voice)
	}
	raw, err := ov.Encode(KeyVoice)
	if err != nil || strings.Contains(string(raw), "api_key_file") || strings.Contains(string(raw), "/keys/") {
		t.Fatalf("encoded = %s, %v", raw, err)
	}

	ov.Voice = &VoiceConfig{TranscribeURL: "http://speech.example.test/v1"}
	if _, err := ov.Apply(base); err == nil {
		t.Fatal("plain http to another host was applied")
	}
	if _, err := NormalizeVoice(VoiceConfig{TranscribeURL: "https://user:pw@speech.example.test/v1"}); err == nil || strings.HasPrefix(err.Error(), "config: ") {
		t.Fatalf("credentials in the URL: %v", err)
	}
	ov.Clear(KeyVoice)
	if ov.Has(KeyVoice) {
		t.Fatal("Clear left the voice override")
	}
}
