package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// wav builds a recording of samples at rate with channels and bits.
func wav(samples int, rate uint32, channels, bits uint16) []byte {
	data := samples * int(channels) * int(bits) / 8
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+data))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, channels)
	_ = binary.Write(&b, binary.LittleEndian, rate)
	_ = binary.Write(&b, binary.LittleEndian, rate*uint32(channels)*uint32(bits)/8)
	_ = binary.Write(&b, binary.LittleEndian, channels*bits/8)
	_ = binary.Write(&b, binary.LittleEndian, bits)
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(data))
	b.Write(make([]byte, data))
	return b.Bytes()
}

func TestCheckWAV(t *testing.T) {
	length, err := CheckWAV(wav(SampleRate*3/2, SampleRate, 1, 16))
	if err != nil || length != 1500*time.Millisecond {
		t.Fatalf("CheckWAV = %v, %v; want 1.5s", length, err)
	}
	// A chunk before fmt (LIST) is skipped.
	plain := wav(SampleRate, SampleRate, 1, 16)
	list := append([]byte("LIST\x04\x00\x00\x00abcd"), plain[12:]...)
	withList := append(append([]byte{}, plain[:12]...), list...)
	if _, err := CheckWAV(withList); err != nil {
		t.Fatalf("a LIST chunk: %v", err)
	}
	for name, b := range map[string][]byte{
		"empty":     nil,
		"not riff":  []byte(strings.Repeat("x", 64)),
		"stereo":    wav(100, SampleRate, 2, 16),
		"48 kHz":    wav(100, 48000, 1, 16),
		"8-bit":     wav(100, SampleRate, 1, 8),
		"truncated": wav(SampleRate, SampleRate, 1, 16)[:200],
	} {
		if _, err := CheckWAV(b); !errors.Is(err, ErrAudio) {
			t.Errorf("%s: err = %v, want ErrAudio", name, err)
		}
	}
	if _, err := CheckWAV(wav(SampleRate*(MaxSeconds+1), SampleRate, 1, 16)); !errors.Is(err, ErrTooLong) {
		t.Errorf("too long: err = %v", err)
	}
}

func TestTranscribeSendsTheRecordingAndReadsText(t *testing.T) {
	recording := wav(SampleRate, SampleRate, 1, 16)
	var got struct {
		auth, model, language, format string
		file                          []byte
		fileType                      string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("parse: %v", err)
		}
		got.auth = r.Header.Get("Authorization")
		got.model = r.FormValue("model")
		got.language = r.FormValue("language")
		got.format = r.FormValue("response_format")
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("file: %v", err)
		}
		got.file, _ = io.ReadAll(f)
		got.fileType = h.Header.Get("Content-Type")
		_, _ = io.WriteString(w, `{"text":"  Plan the\n spring   launch. "}`)
	}))
	defer srv.Close()

	text, err := Transcribe(context.Background(), NewClient(5*time.Second),
		Endpoint{URL: srv.URL, Model: "whisper-1", Language: "en", Key: "k-123"}, recording)
	if err != nil {
		t.Fatal(err)
	}
	if text != "Plan the spring launch." {
		t.Errorf("text = %q", text)
	}
	if got.auth != "Bearer k-123" || got.model != "whisper-1" || got.language != "en" || got.format != "json" {
		t.Errorf("request = %+v", got)
	}
	if !bytes.Equal(got.file, recording) || got.fileType != "audio/wav" {
		t.Errorf("file: %d bytes of %q", len(got.file), got.fileType)
	}

	// No key and no model: neither is sent.
	text, err = Transcribe(context.Background(), NewClient(5*time.Second), Endpoint{URL: srv.URL}, recording)
	if err != nil || got.auth != "" || got.model != "" || got.language != "" {
		t.Errorf("bare endpoint: %q %v %+v", text, err, got)
	}
}

func TestTranscribeRefusals(t *testing.T) {
	recording := wav(SampleRate/10, SampleRate, 1, 16)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a redirect was followed: the recording reached another address")
	}))
	defer elsewhere.Close()
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"openai error", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key\nprovided"}}`)
		}, "answered 401: Incorrect API key provided"},
		{"whisper.cpp error", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"failed to read audio data"}`)
		}, "answered 400: failed to read audio data"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		}, "answered 307"},
		{"no text", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"segments":[]}`)
		}, "no text field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := Transcribe(context.Background(), NewClient(5*time.Second), Endpoint{URL: srv.URL}, recording)
			if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrFailed with %q", err, tc.want)
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	_, err := Transcribe(context.Background(), NewClient(time.Second), Endpoint{URL: url + "/v1?token=hidden"}, recording)
	if !errors.Is(err, ErrFailed) || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		" [BLANK_AUDIO]\n": "",
		"(silence)":        "",
		"[Music] hello":    "[Music] hello",
		"one\ntwo  three ": "one two three",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	long := Clean(strings.Repeat("word ", MaxText))
	if len(long) > MaxText || strings.HasSuffix(long, " ") || !strings.HasSuffix(long, "word") {
		t.Errorf("long text: %d bytes, ends %q", len(long), long[len(long)-6:])
	}
}

// TestFailureRedactsKeyAndURL: an endpoint that echoes the key or the URL
// it was called at gets neither repeated, and the failure carries its status.
func TestFailureRedactsKeyAndURL(t *testing.T) {
	const key = "sk-live-abcdef0123456789"
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"key `+key+` is not allowed at `+srvURL+`/v1?tenant=t-secret"}`)
	}))
	defer srv.Close()
	srvURL = srv.URL
	ep := Endpoint{URL: srv.URL + "/v1?tenant=t-secret", Key: key}
	_, err := Transcribe(context.Background(), NewClient(5*time.Second), ep, SilentWAV(time.Second))
	var f *Failure
	if !errors.As(err, &f) || !errors.Is(err, ErrFailed) || f.Status != http.StatusForbidden || !f.Reached() {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "t-secret") || !strings.Contains(err.Error(), "[key]") {
		t.Fatalf("not redacted: %v", err)
	}

	srv.Close()
	_, err = Transcribe(context.Background(), NewClient(time.Second), ep, SilentWAV(time.Second))
	if !errors.As(err, &f) || f.Reached() {
		t.Fatalf("unreachable = %#v", err)
	}
	_, err = Transcribe(context.Background(), NewClient(time.Second), Endpoint{URL: "http://[::1"}, SilentWAV(time.Second))
	if !errors.As(err, &f) || strings.Contains(err.Error(), "[::1") {
		t.Fatalf("bad URL = %v", err)
	}
}

func TestSilentWAV(t *testing.T) {
	b := SilentWAV(time.Second)
	length, err := CheckWAV(b)
	if err != nil || length != time.Second || len(b) != 44+SampleRate*2 {
		t.Fatalf("SilentWAV: %v, %v, %d bytes", length, err, len(b))
	}
}
