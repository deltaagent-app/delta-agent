package orchestrator

import (
	"errors"
	"strings"
	"testing"
)

func TestTriggerPlaceholderRendering(t *testing.T) {
	p, err := parseTriggerPayload([]byte(`{"a":{"b":[10,{"c":"deep"}]},"nil":null,"obj":{"x":"<y>"},"n":1.50}`), true)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"{{payload.a.b.0}}":     "10",
		"{{payload.a.b.1.c}}":   "deep",
		"{{payload.a.b.9}}":     "",
		"{{payload.a.b.x}}":     "",
		"{{payload.nil}}":       "",
		"{{payload.obj}}":       `{"x":"<y>"}`,
		"{{payload.n}}":         "1.50",
		"{{payload.missing.z}}": "",
		"{{  payload.a.b.0  }}": "10",
		"{{payload}}":           `{"a":{"b":[10,{"c":"deep"}]},"nil":null,"obj":{"x":"<y>"},"n":1.50}`,
		"{{other.a}}":           "{{other.a}}",
		"{{payloads.a}}":        "{{payloads.a}}",
	}
	for in, want := range cases {
		got, err := renderTriggerBrief("["+in+"]", nil)
		if err != nil {
			t.Fatal(err)
		}
		// Without a payload every placeholder renders empty.
		if triggerPlaceholder.MatchString(in) && got != "[]" {
			t.Errorf("no payload: %s -> %q", in, got)
		}
		got, err = renderTriggerBrief("["+in+"]", p)
		if err != nil {
			t.Fatal(err)
		}
		lead, _, _ := strings.Cut(got, "\n\n"+triggerPayloadHeading)
		if lead != "["+want+"]" {
			t.Errorf("%s -> %q, want %q", in, lead, "["+want+"]")
		}
	}
}

func TestTriggerPayloadParsing(t *testing.T) {
	if p, err := parseTriggerPayload([]byte("  \n"), true); p != nil || err != nil {
		t.Fatalf("blank body = %+v, %v", p, err)
	}
	if _, err := parseTriggerPayload([]byte{0xff, 0xfe}, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("non-UTF-8 text = %v", err)
	}
	if _, err := parseTriggerPayload([]byte(`{"a":1} {"b":2}`), true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("two JSON documents = %v", err)
	}
	if _, err := parseTriggerPayload([]byte(`{"a":`), true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("truncated JSON = %v", err)
	}
	// Text that looks like JSON stays text without a JSON content type.
	p, err := parseTriggerPayload([]byte(`{"a":1}`), false)
	if err != nil || p.json || p.lookup(".a") != "" || p.lookup("") != `{"a":1}` {
		t.Fatalf("text payload = %+v, %v", p, err)
	}
	brief, err := renderTriggerBrief("x", &triggerPayload{display: "`````"})
	if err != nil || !strings.HasSuffix(brief, "``````text\n`````\n``````") {
		t.Fatalf("fence did not outgrow the payload: %q", brief)
	}
	if _, err := renderTriggerBrief(strings.Repeat("{{payload}}", 10), &triggerPayload{
		json: true, compact: strings.Repeat("x", 60<<10), display: "x",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized brief = %v", err)
	}
}

func TestTriggerSecrets(t *testing.T) {
	secret, hash, err := newTriggerSecret()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, triggerSecretPrefix) || len(secret) != len(triggerSecretPrefix)+43 ||
		len(hash) != 64 || strings.Contains(hash, secret) {
		t.Fatalf("secret %q hash %q", secret, hash)
	}
	if !triggerSecretMatches(secret, hash) || triggerSecretMatches(secret+"x", hash) ||
		triggerSecretMatches("", hash) || triggerSecretMatches(secret, dummyTriggerHash) {
		t.Fatal("secret comparison is wrong")
	}
	other, _, _ := newTriggerSecret()
	if other == secret {
		t.Fatal("secrets repeat")
	}
	for key, ok := range map[string]bool{
		"":                         true,
		"build-42":                 true,
		strings.Repeat("k", 255):   true,
		strings.Repeat("k", 256):   false,
		"tab\tkey":                 false,
		"café":                     false,
		"  spaced key with words ": true,
	} {
		if _, err := normalizeIdempotencyKey(key); (err == nil) != ok {
			t.Errorf("normalizeIdempotencyKey(%q) err = %v", key, err)
		}
	}
}
