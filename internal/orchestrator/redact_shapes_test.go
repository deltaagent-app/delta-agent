package orchestrator

import (
	"strings"
	"testing"
)

// Fake credentials, built at run time so no scanner mistakes this file for a
// leak.
func fakeCred(prefix string, n int) string {
	const alnum = "aB3dE5gH7jK9mN1pQ2rS4tU6vW8xY0z"
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; b.Len() < len(prefix)+n; i++ {
		b.WriteByte(alnum[i%len(alnum)])
	}
	return b.String()
}

func TestMaskTokenShapes(t *testing.T) {
	gh := fakeCred("ghp_", 36)
	pat := fakeCred("github_pat_", 82)
	oa := fakeCred("sk-proj-", 60)
	ant := fakeCred("sk-ant-api03-", 90)
	slack := "xox" + "b-1234567890-abcdefGHIJ"
	aws := "AKIA" + "IOSFODNN7EXAMPL3"
	awsSecret := "wJalrXUtnFEMI/K7MDENG" + "/bPxRfiCYEXAMPLEKEY"
	stripe := fakeCred("sk_live_", 24)
	google := fakeCred("AIza", 35)
	gitlab := fakeCred("glpat-", 20)
	linear := fakeCred("lin_api_", 40)
	hf := fakeCred("hf_", 34)
	npm := fakeCred("npm_", 36)
	bearer := fakeCred("eyJ", 40)

	cases := []struct{ in, want string }{
		{"GH_TOKEN " + gh + " end", "GH_TOKEN [token github] end"},
		{"pat " + pat, "pat [token github]"},
		{"key=" + oa, "key=[token openai]"},
		{"x " + ant + ".", "x [token anthropic]."},
		{"slack " + slack, "slack [token slack]"},
		{"id " + aws + " ok", "id [token aws] ok"},
		{"aws_secret_access_key = " + awsSecret, "aws_secret_access_key = [token aws]"},
		{"stripe " + stripe, "stripe [token stripe]"},
		{"maps " + google, "maps [token google]"},
		{"gl " + gitlab, "gl [token gitlab]"},
		{"lin " + linear, "lin [token linear]"},
		{"hf " + hf, "hf [token huggingface]"},
		{"npm " + npm, "npm [token npm]"},
		{"> Authorization: Bearer " + bearer, "> Authorization: Bearer [token]"},
		{`curl -H "X-Api-Key: ` + bearer + `"`, `curl -H "X-Api-Key: [token]"`},
		{"psql postgres://app:s3cretPass@db:5432/x", "psql postgres://app:[password]@db:5432/x"},
		{"GET https://api.example.com/v1?api_key=abc123def456ghi&x=1", "GET https://api.example.com/v1?api_key=[token]&x=1"},
		{"OPENAI_API_KEY=abc123def456ghi\nPATH=/usr/bin", "OPENAI_API_KEY=[token]\nPATH=/usr/bin"},
		{"export DB_PASSWORD=hunter2hunter2", "export DB_PASSWORD=[token]"},
		{`{"client_secret": "a1b2c3d4e5f6g7h8"}`, `{"client_secret": "[token]"}`},
		{"-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH " + "PRIVATE KEY-----\nafter",
			"[private key]\nafter"},
		{"-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEow (truncated", "[private key]"},
	}
	for _, c := range cases {
		if got := maskTokenShapes(c.in); got != c.want {
			t.Errorf("maskTokenShapes(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
		if again := maskTokenShapes(c.want); again != c.want {
			t.Errorf("masking %q again gave %q", c.want, again)
		}
	}

	// Look-alikes that are not credentials stay as they are.
	keep := []string{
		"pip install scikit-learn; sk-learn is not the package name",
		"sk-2024-annual-report",          // too short for a key
		"ghp_" + strings.Repeat("x", 36), // placeholder: no digit
		"MAX_TOKENS=8192",
		"TOKEN_LIMIT=100000000",
		"token = os.environ[\"TOKEN\"]",
		"GITHUB_TOKEN=${{ secrets.GITHUB_TOKEN }}",
		"password: z.string().min(8)",
		"api_key: process.env.API_KEY",
		"PWD=/home/user/project2",
		"Authorization: Bearer YOUR_TOKEN_HERE",
		"git@github.com:org/repo.git",
		"https://example.com:443/path@v2",
		"?page_token=abc123def456ghi789",
		"AKIA is a prefix",
		"see /etc/passwd",
		"[secret STRIPE_KEY] and [connection github]",
	}
	for _, s := range keep {
		if got := maskTokenShapes(s); got != s {
			t.Errorf("maskTokenShapes(%q) = %q, want it unchanged", s, got)
		}
	}
}

func TestSecretMaskerEscapedValuesAndJSON(t *testing.T) {
	m := newSecretMasker([]maskedValue{{`p&ss"word<1>`, "[secret PW]"}})
	if got := m.Mask(`<p>p&amp;ss&#34;word&lt;1&gt;</p>`); got != `<p>[secret PW]</p>` {
		t.Errorf("HTML-escaped value: %q", got)
	}
	if got := m.Mask(`{"cmd":"echo p\u0026ss\"word\u003c1\u003e"}`); got != `{"cmd":"echo [secret PW]"}` {
		t.Errorf("JSON-escaped value: %q", got)
	}

	raw := `{"text":"key p\u0026ss\"word\u003c1\u003e","n":3,"list":["` + fakeCred("ghp_", 36) + `"]}`
	got := m.MaskJSON(raw)
	if strings.Contains(got, "word") || strings.Contains(got, "ghp_") ||
		!strings.Contains(got, `"key [secret PW]"`) || !strings.Contains(got, `"[token github]"`) || !strings.Contains(got, `"n":3`) {
		t.Errorf("MaskJSON = %s", got)
	}
	clean := `{"b":1, "a":"plain"}`
	if m.MaskJSON(clean) != clean {
		t.Error("MaskJSON rewrote a payload with nothing to mask")
	}
	var none *secretMasker
	if none.HasValues() || none.Mask("plain") != "plain" || none.Mask("t "+fakeCred("ghp_", 36)) != "t [token github]" {
		t.Error("a nil masker must still mask credential shapes, and only them")
	}
}
