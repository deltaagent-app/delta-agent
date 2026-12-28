package orchestrator

import (
	"regexp"
	"strings"
)

// Credentials Delta Agent never stored can still reach a conversation: a key in
// the agent's own environment, a token in a config file it reads, a URL with
// a password in a failing command. maskTokenShapes replaces text shaped like
// a well-known credential with a label naming its kind ("[token github]"), or
// "[token]" / "[password]" / "[private key]" where only the surrounding text
// (a header, an assignment, a URL) says what it is.
//
// The shapes are deliberately narrow: a fixed vendor prefix and length, or a
// name that says "secret" next to a value that holds both letters and digits,
// so words, placeholders (xxxx, YOUR_TOKEN_HERE) and variable references
// ($TOKEN, ${{ secrets.X }}) stay. Each shape has needles that must appear
// before its regexp runs, so ordinary text costs a few substring scans.
// Masking twice changes nothing: no label matches a shape.

type tokenShape struct {
	label string
	// needles: the regexp runs only when one of them is in the text; fold
	// compares them with the text lowercased (the needles are lowercase).
	needles []string
	fold    bool
	re      *regexp.Regexp
	// group is the submatch holding the credential; 0 is the whole match.
	group int
	// mixed requires the credential to hold an ASCII letter and an ASCII
	// digit.
	mixed bool
}

var tokenShapes = []tokenShape{
	{label: "[private key]", needles: []string{"PRIVATE KEY-----"},
		re: regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?s:.*?)(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z)`)},
	{label: "[token anthropic]", needles: []string{"sk-ant-"}, mixed: true,
		re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{label: "[token openai]", needles: []string{"sk-"}, mixed: true,
		re: regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{32,}`)},
	{label: "[token github]", needles: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, mixed: true,
		re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})`)},
	{label: "[token gitlab]", needles: []string{"glpat-"}, mixed: true,
		re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{label: "[token slack]", needles: []string{"xox", "xapp-"}, mixed: true,
		re: regexp.MustCompile(`\b(?:xox[abposre]|xapp)-[A-Za-z0-9-]{10,}`)},
	{label: "[token stripe]", needles: []string{"k_live_", "k_test_", "whsec_"}, mixed: true,
		re: regexp.MustCompile(`\b(?:[sr]k_(?:live|test)_[A-Za-z0-9]{16,}|whsec_[A-Za-z0-9]{20,})`)},
	{label: "[token google]", needles: []string{"AIza"},
		re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{label: "[token linear]", needles: []string{"lin_api_"}, mixed: true,
		re: regexp.MustCompile(`\blin_api_[A-Za-z0-9]{32,}`)},
	{label: "[token huggingface]", needles: []string{"hf_"}, mixed: true,
		re: regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`)},
	{label: "[token npm]", needles: []string{"npm_"}, mixed: true,
		re: regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36,}`)},
	{label: "[token aws]", needles: []string{"AKIA", "ASIA", "ABIA", "ACCA"},
		re: regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}\b`)},
	// An AWS secret access key has no prefix; only its name gives it away.
	{label: "[token aws]", needles: []string{"secret"}, fold: true, group: 1, mixed: true,
		re: regexp.MustCompile(`(?i)(?:aws_?secret_?access_?key|aws_?secret_?key|secret_?access_?key)["']?\s*[:=]\s*["']?([A-Za-z0-9/+]{40})`)},
	// Authorization: Bearer <token>, as curl -v prints it.
	{label: "[token]", needles: []string{"authorization"}, fold: true, group: 1, mixed: true,
		re: regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|bot|digest)\s+([A-Za-z0-9._~+/=-]{12,})`)},
	{label: "[token]", needles: []string{"api-key", "auth-token", "access-token", "private-token"}, fold: true, group: 1, mixed: true,
		re: regexp.MustCompile(`(?i)\b(?:x-)?(?:goog-)?(?:api-key|auth-token|access-token|private-token)["']?\s*:\s*["']?([A-Za-z0-9._~+/=-]{12,})`)},
	// scheme://user:password@host
	{label: "[password]", needles: []string{"://"}, group: 1,
		re: regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/:@'"<>]+:([^\s/@'"<>]+)@`)},
	// ?api_key=…, &token=…, a signed URL's signature.
	{label: "[token]", needles: []string{"key=", "token=", "secret=", "password=", "passwd=", "sig=", "signature=", "credential="}, fold: true, group: 1, mixed: true,
		re: regexp.MustCompile(`(?i)[?&](?:api[_-]?key|apikey|access[_-]?token|auth[_-]?token|id[_-]?token|refresh[_-]?token|token|client[_-]?secret|secret|password|passwd|sig|signature|key|x-amz-signature|x-amz-credential|x-amz-security-token)=([^&\s"'<>#]{12,})`)},
	// GITHUB_TOKEN=…, password: …, "api_key": "…" — an env dump or a config
	// file. The name must end in the word, so MAX_TOKENS=8192 stays.
	{label: "[token]", needles: []string{"token", "secret", "password", "passwd", "key"}, fold: true, group: 1, mixed: true,
		re: regexp.MustCompile(`(?im)(?:^|[\s{,;(])(?:export\s+)?["']?[A-Za-z0-9_.-]*?(?:token|secret|password|passwd|api[_-]?key|apikey|access[_-]?key|secret[_-]?key|private[_-]?key)["']?\s*[:=]\s*["']?([^\s"'` + "`" + `,;(){}\[\]<>|\\]{8,})`)},
}

// maskTokenShapes replaces every credential-shaped run of s with its label.
func maskTokenShapes(s string) string {
	if len(s) < minMaskedValue {
		return s
	}
	lower := ""
	for i := range tokenShapes {
		sh := &tokenShapes[i]
		hay := s
		if sh.fold {
			if lower == "" {
				// Lowered once: a replacement only removes needles, so a
				// stale copy at worst runs a regexp that finds nothing.
				lower = strings.ToLower(s)
			}
			hay = lower
		}
		found := false
		for _, n := range sh.needles {
			if strings.Contains(hay, n) {
				found = true
				break
			}
		}
		if found {
			s = sh.replace(s)
		}
	}
	return s
}

func (sh *tokenShape) replace(s string) string {
	matches := sh.re.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[2*sh.group], m[2*sh.group+1]
		if start < 0 || start < last {
			continue
		}
		cred := s[start:end]
		// A label from an earlier pass, or a value that is a word or a
		// placeholder rather than a credential.
		if strings.HasPrefix(cred, "[") || (sh.mixed && !letterAndDigit(cred)) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(sh.label)
		last = end
	}
	if b.Len() == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func letterAndDigit(s string) bool {
	letter, digit := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			letter = true
		}
		if letter && digit {
			return true
		}
	}
	return false
}
