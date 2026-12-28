// Package speech turns a short recording into text through an
// OpenAI-compatible transcription endpoint: whisper.cpp's server, a
// faster-whisper server or a hosted speech API. It only relays: the audio
// stays in memory for one request and is never written anywhere.
package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The recording the browser sends: 16 kHz mono 16-bit PCM WAV, which every
// engine accepts without a converter.
const (
	SampleRate = 16000
	// MaxSeconds is the longest recording accepted.
	MaxSeconds = 180
	// MaxAudioBytes is a MaxSeconds recording with room for its header.
	MaxAudioBytes = MaxSeconds*SampleRate*2 + 4096
	// maxResponse bounds what an endpoint may answer.
	maxResponse = 1 << 20
	// MaxText bounds the transcript handed back.
	MaxText = 32 << 10
)

var (
	// ErrAudio is a recording that is not the WAV this package accepts.
	ErrAudio = errors.New("send a 16 kHz mono 16-bit PCM WAV recording")
	// ErrTooLong is a recording over MaxSeconds.
	ErrTooLong = fmt.Errorf("a recording may last at most %d seconds", MaxSeconds)
	// ErrFailed is an endpoint that could not be reached or refused the
	// recording. The wrapped message says which, never what was said.
	ErrFailed = errors.New("speech to text failed")
)

// Failure is how Transcribe reports ErrFailed: Status is the endpoint's HTTP
// status, 0 when no answer came. Reason never holds the endpoint's URL, its
// key or what was said.
type Failure struct {
	Status int
	Reason string
}

func (f *Failure) Error() string { return ErrFailed.Error() + ": " + f.Reason }
func (f *Failure) Unwrap() error { return ErrFailed }

// Reached reports whether the endpoint answered, whatever it answered.
func (f *Failure) Reached() bool { return f.Status != 0 }

// Endpoint is where recordings go.
type Endpoint struct {
	URL      string
	Model    string
	Language string
	// Key is sent as a bearer token when set.
	Key string
}

// NewClient is the client for an endpoint: it never follows a redirect, so
// a recording reaches only the configured address.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// CheckWAV checks that b is the recording this package accepts and returns
// its length.
func CheckWAV(b []byte) (time.Duration, error) {
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0, ErrAudio
	}
	var format bool
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		body := off + 8
		switch id {
		case "fmt ":
			if size < 16 || body+16 > len(b) {
				return 0, ErrAudio
			}
			f := b[body : body+16]
			pcm := binary.LittleEndian.Uint16(f[0:2]) == 1
			channels := binary.LittleEndian.Uint16(f[2:4])
			rate := binary.LittleEndian.Uint32(f[4:8])
			bits := binary.LittleEndian.Uint16(f[14:16])
			if !pcm || channels != 1 || rate != SampleRate || bits != 16 {
				return 0, ErrAudio
			}
			format = true
		case "data":
			if !format || size%2 != 0 || body+size > len(b) {
				return 0, ErrAudio
			}
			length := time.Duration(size/2) * time.Second / SampleRate
			if length > MaxSeconds*time.Second {
				return 0, ErrTooLong
			}
			return length, nil
		}
		if size < 0 || body+size+size%2 > len(b) {
			return 0, ErrAudio
		}
		off = body + size + size%2
	}
	return 0, ErrAudio
}

// Transcribe sends wav to ep and returns the text it heard, with
// whitespace collapsed and an engine's silence marker ("[BLANK_AUDIO]")
// read as nothing.
func Transcribe(ctx context.Context, client *http.Client, ep Endpoint, wav []byte) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="recording.wav"`)
	header.Set("Content-Type", "audio/wav")
	part, err := form.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(wav); err != nil {
		return "", err
	}
	fields := [][2]string{{"response_format", "json"}, {"temperature", "0"}}
	if ep.Model != "" {
		fields = append(fields, [2]string{"model", ep.Model})
	}
	if ep.Language != "" {
		fields = append(fields, [2]string{"language", ep.Language})
	}
	for _, f := range fields {
		if err := form.WriteField(f[0], f[1]); err != nil {
			return "", err
		}
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, &body)
	if err != nil {
		// The error repeats the URL: say what is wrong without it.
		return "", &Failure{Reason: "transcribe_url is not a URL this server can send to"}
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	if ep.Key != "" {
		req.Header.Set("Authorization", "Bearer "+ep.Key)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &Failure{Reason: redact(reachError(err), ep)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return "", &Failure{Status: resp.StatusCode, Reason: redact("reading the answer: "+err.Error(), ep)}
	}
	if len(raw) > maxResponse {
		return "", &Failure{Status: resp.StatusCode, Reason: fmt.Sprintf("the answer is larger than %d bytes", maxResponse)}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &Failure{Status: resp.StatusCode, Reason: redact(fmt.Sprintf("the endpoint answered %d%s", resp.StatusCode, refusal(raw)), ep)}
	}
	var out struct {
		Text  *string         `json:"text"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Text == nil {
		return "", &Failure{Status: resp.StatusCode, Reason: "the answer has no text field; is transcribe_url an OpenAI-compatible transcription endpoint?"}
	}
	return Clean(*out.Text), nil
}

// silence is what whisper.cpp writes for a recording without speech.
var silence = regexp.MustCompile(`^\s*[\[(](?i:blank[_ ]audio|silence|no speech)[\])]\s*$`)

// Clean collapses whitespace, reads a silence marker as nothing and keeps
// at most MaxText bytes, cut at a word.
func Clean(text string) string {
	if silence.MatchString(text) {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= MaxText {
		return text
	}
	cut := strings.LastIndexByte(text[:MaxText], ' ')
	if cut <= 0 {
		cut = MaxText
		for cut > 0 && !utf8Start(text[cut]) {
			cut--
		}
	}
	return text[:cut]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// refusal is the endpoint's own error message, short and on one line.
func refusal(raw []byte) string {
	var body struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Error == nil {
		return ""
	}
	msg := ""
	switch e := body.Error.(type) {
	case string:
		msg = e
	case map[string]any:
		msg, _ = e["message"].(string)
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" {
		return ""
	}
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200]) + "…"
	}
	return ": " + msg
}

// redact removes the endpoint's key and URL from a message an endpoint or
// the network stack wrote: an endpoint may echo the key it refused, and a
// URL can carry a query an admin did not mean to show.
func redact(msg string, ep Endpoint) string {
	if len(ep.Key) >= 4 {
		msg = strings.ReplaceAll(msg, ep.Key, "[key]")
	}
	if ep.URL != "" {
		msg = strings.ReplaceAll(msg, ep.URL, "[transcribe_url]")
		if u, err := url.Parse(ep.URL); err == nil && u.RawQuery != "" {
			msg = strings.ReplaceAll(msg, u.RawQuery, "[query]")
		}
	}
	return msg
}

// SilentWAV is d of silence as the WAV this package accepts: what a test
// of an endpoint sends, so no word of anyone's leaves the machine.
func SilentWAV(d time.Duration) []byte {
	samples := int(d * SampleRate / time.Second)
	b := make([]byte, 44+samples*2)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+samples*2))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:], 1) // mono
	binary.LittleEndian.PutUint32(b[24:], SampleRate)
	binary.LittleEndian.PutUint32(b[28:], SampleRate*2)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(samples*2))
	return b
}

// reachError says why the endpoint could not be reached without repeating
// its URL, which can carry a query an admin did not mean to show.
func reachError(err error) string {
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return "the endpoint did not answer in time"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return "the endpoint could not be reached: " + urlErr.Err.Error()
	}
	return "the endpoint could not be reached"
}
