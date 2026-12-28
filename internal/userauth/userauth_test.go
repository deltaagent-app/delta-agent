package userauth

import (
	"strings"
	"testing"
)

func TestPasswordRoundTrip(t *testing.T) {
	t.Cleanup(SetTestIterations(1000))
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha512$1000$") {
		t.Fatalf("hash %q does not record its scheme and count", h)
	}
	if !VerifyPassword(h, "correct horse battery") {
		t.Fatal("the right password did not verify")
	}
	if VerifyPassword(h, "correct horse batterY") {
		t.Fatal("a wrong password verified")
	}
	h2, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if h == h2 {
		t.Fatal("two hashes of one password share a salt")
	}
}

func TestVerifyRejectsMalformedHashes(t *testing.T) {
	t.Cleanup(SetTestIterations(1000))
	for _, stored := range []string{
		"",
		"plain",
		"pbkdf2-sha512$0$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"pbkdf2-sha512$99999999999$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"bcrypt$1000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"pbkdf2-sha512$1000$!!$AAAA",
	} {
		if VerifyPassword(stored, "anything at all") {
			t.Errorf("VerifyPassword(%q) matched", stored)
		}
	}
	if VerifyPassword("x", strings.Repeat("a", MaxPasswordLength+1)) {
		t.Error("an over-long password matched")
	}
}

func TestCheckPassword(t *testing.T) {
	for _, tc := range []struct {
		pw string
		ok bool
	}{
		{"short", false},
		{"          ", false},
		{"ten chars!", true},
		{"ééééééééééé", true},
		{strings.Repeat("a", MaxPasswordLength+1), false},
	} {
		if err := CheckPassword(tc.pw); (err == nil) != tc.ok {
			t.Errorf("CheckPassword(%q) = %v, want ok %v", tc.pw, err, tc.ok)
		}
	}
}

func TestNormalizeUsername(t *testing.T) {
	for in, want := range map[string]string{
		"Ada":           "ada",
		" ada.l-ove_1 ": "ada.l-ove_1",
		"9lives":        "9lives",
	} {
		got, err := NormalizeUsername(in)
		if err != nil || got != want {
			t.Errorf("NormalizeUsername(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".dot", "-dash", "a b", "naïve", "a/b", strings.Repeat("a", 41)} {
		if _, err := NormalizeUsername(in); err == nil {
			t.Errorf("NormalizeUsername(%q) accepted", in)
		}
	}
}

func TestNormalizeDisplayName(t *testing.T) {
	if got, err := NormalizeDisplayName("  Ada Lovelace "); err != nil || got != "Ada Lovelace" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := NormalizeDisplayName("bad\nname"); err == nil {
		t.Fatal("a control character was accepted")
	}
	if _, err := NormalizeDisplayName(strings.Repeat("x", 81)); err == nil {
		t.Fatal("an 81-character name was accepted")
	}
}

func TestTokens(t *testing.T) {
	s, err := NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	if !IsSessionToken(s) || IsAPIToken(s) {
		t.Fatalf("session token %q misclassified", s)
	}
	if !IsAPIToken(a) || IsSessionToken(a) {
		t.Fatalf("API token %q misclassified", a)
	}
	// An agent's run token must never look like a user's credential.
	if IsAPIToken("plt_run_abc") || IsSessionToken("plt_run_abc") {
		t.Fatal("a run token looks like a user token")
	}
	if HashToken(s) == HashToken(a) || len(HashToken(s)) != 64 {
		t.Fatal("token hashes are not distinct hex SHA-256")
	}
}

func TestRoles(t *testing.T) {
	if !ValidRole(RoleAdmin) || !ValidRole(RoleOperator) || !ValidRole(RoleViewer) || ValidRole("owner") {
		t.Fatal("ValidRole is wrong")
	}
	if !(RoleRank(RoleAdmin) > RoleRank(RoleOperator) && RoleRank(RoleOperator) > RoleRank(RoleViewer) && RoleRank(RoleViewer) > RoleRank("")) {
		t.Fatal("RoleRank does not order the roles")
	}
}
