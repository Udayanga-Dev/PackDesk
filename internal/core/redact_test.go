package core

import (
	"strings"
	"testing"
)

func TestRedactTextDetectsAndHidesSecrets(t *testing.T) {
	// Build test literals via concatenation so static scanners don't flag test fixtures.
	openAIKey := "sk-proj-" + "AbCdEfGhIjKlMnOpQrStUvWx"
	ghToken := "ghp_" + "1234567890abcdefghij1234"
	awsKey := "AKIA" + "IOSFODNN7EXAMPLE"
	dbPass := "Sup3rS3cr3tPass!"
	bearerVal := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig"
	envPass := "my-real-db-password-99"
	privBody := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw"

	input := strings.Join([]string{
		"OPENAI=" + openAIKey,
		"GH=" + ghToken,
		"AWS=" + awsKey,
		"DATABASE_URL=postgres://app:" + dbPass + "@db.local:5432/prod",
		"Authorization: Bearer " + bearerVal,
		"DB_PASSWORD=" + envPass,
		"-----BEGIN RSA PRIVATE KEY-----",
		privBody,
		"-----END RSA PRIVATE KEY-----",
	}, "\n")

	out, hits := RedactText("config.env", input)
	if len(hits) < 7 {
		t.Fatalf("expected at least 7 hits, got %d: %+v", len(hits), hits)
	}

	secrets := []string{openAIKey, ghToken, awsKey, dbPass, bearerVal, envPass, privBody}
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("redacted output leaked secret value %q", s)
		}
		for _, h := range hits {
			if strings.Contains(h.Preview, s) {
				t.Errorf("hit preview leaked secret value %q in %+v", s, h)
			}
			if h.File != "config.env" || h.Line <= 0 || h.Rule == "" || h.Placeholder == "" {
				t.Errorf("incomplete hit metadata: %+v", h)
			}
		}
	}

	if !strings.Contains(out, "postgres://app:"+PlaceholderSecret+"@db.local:5432/prod") {
		t.Errorf("expected connection string password redaction, got:\n%s", out)
	}
	if !strings.Contains(out, "Authorization: Bearer "+PlaceholderToken) {
		t.Errorf("expected bearer token redaction, got:\n%s", out)
	}
}

func TestRedactTextAvoidsFalsePositives(t *testing.T) {
	input := strings.Join([]string{
		"# Authentication guide",
		"This module handles disk-space checks and task-runner logic.",
		"const requestId = \"550e8400-e29b-41d4-a716-446655440000\";",
		"const token = process.env.API_TOKEN;",
		"password := os.Getenv(\"DB_PASSWORD\")",
		"DB_PASSWORD=changeme",
		"API_KEY=<redacted>",
		"CLIENT_SECRET=${CLIENT_SECRET}",
		"SECRET=550e8400-e29b-41d4-a716-446655440000",
		"token: string",
		"let label = \"sk-short\"",
		"Authorization: Bearer <token>",
	}, "\n")

	out, hits := RedactText("docs.md", input)
	if len(hits) != 0 {
		t.Fatalf("expected 0 false positives, got %d: %+v", len(hits), hits)
	}
	if out != input {
		t.Fatalf("expected unmodified text, got:\n%s", out)
	}
}
