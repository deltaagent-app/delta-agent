package projectfs

import "testing"

func TestSecretLooking(t *testing.T) {
	for _, rel := range []string{
		".env", ".env.local", ".ENV.production", "config/.env", "deploy/prod.env", ".envrc",
		"certs/server.pem", "tls.key", "keystore.jks", "android/app/upload.keystore",
		"id_rsa", "home/.ssh/config", ".gnupg/pubring.kbx", ".ssh", ".npmrc", ".netrc",
		"gcp/credentials.json", "secrets.yaml", "infra/prod.tfvars", ".git-credentials",
	} {
		if !SecretLooking(rel) {
			t.Errorf("%s should look like a secret", rel)
		}
	}
	for _, rel := range []string{
		".env.example", ".env.sample", "config/.env.template", "README.md", "id_rsa.pub",
		"src/env.go", "keys", "environment.ts", "docs/secrets.md", ".envrc.d/README", "",
		"monkey", "pem", ".editorconfig",
	} {
		if SecretLooking(rel) {
			t.Errorf("%s should not look like a secret", rel)
		}
	}
}
