package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Content-Security-Policy"); got != CSPHeader {
		t.Errorf("CSP = %q, want %q", got, CSPHeader)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestSecurityHeadersHostAndOriginRejection(t *testing.T) {
	const host = "127.0.0.1:4951"
	h := NewHandler(host, Config{DefaultDir: t.TempDir()})

	// Bad Host header rejected with 403 + security headers.
	req := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/meta", nil)
	req.Host = "evil.example:4951"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad host: got %d, want 403", rec.Code)
	}

	// Cross-origin Origin header rejected with 403 + security headers.
	req = httptest.NewRequest(http.MethodPost, "http://"+host+"/api/scan", strings.NewReader(`{}`))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad origin: got %d, want 403", rec.Code)
	}

	// Cross-site Sec-Fetch-Site rejected by CrossOriginProtection.
	req = httptest.NewRequest(http.MethodPost, "http://"+host+"/api/scan", strings.NewReader(`{}`))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch: got %d, want 403", rec.Code)
	}

	// Valid request returns 200 + security headers.
	req = httptest.NewRequest(http.MethodGet, "http://"+host+"/api/meta", nil)
	req.Host = host
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid meta: got %d, want 200", rec.Code)
	}
}

func TestBrowseSafety(t *testing.T) {
	const host = "127.0.0.1:4951"
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "repo-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "repo-a", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(host, Config{DefaultDir: dir})

	// Missing same-origin header rejected.
	req := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/browse", nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing browse header: got %d, want 403", rec.Code)
	}

	// Valid header lists repo-a with hasGit=true.
	req = httptest.NewRequest(http.MethodGet, "http://"+host+"/api/browse", nil)
	req.Host = host
	req.Header.Set("X-PackDesk-Request", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertSecurityHeaders(t, rec)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid browse: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var resp browseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Directories) != 1 || resp.Directories[0].Name != "repo-a" || !resp.Directories[0].HasGit {
		t.Fatalf("unexpected browse response: %+v", resp.Directories)
	}
}

func TestScanPackAndExportOverwriteGuard(t *testing.T) {
	const host = "127.0.0.1:4951"
	srcDir := t.TempDir()
	outDir := t.TempDir()

	secretVal := "sk-proj-" + "AbCdEfGhIjKlMnOpQrStUvWx"
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte("package main\nvar key = \""+secretVal+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(outDir, "out.md")
	if err := os.WriteFile(existing, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(host, Config{DefaultDir: srcDir})

	post := func(path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+host+path, bytes.NewReader(raw))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+host)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertSecurityHeaders(t, rec)
		return rec
	}

	// Scan.
	rec := post("/api/scan", map[string]any{"root": srcDir})
	if rec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", rec.Code, rec.Body.String())
	}

	// Pack with redaction + preview.
	rec = post("/api/pack", map[string]any{
		"mode":           "bundle",
		"root":           srcDir,
		"files":          []string{"main.go"},
		"redact":         true,
		"includePreview": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pack failed: %d %s", rec.Code, rec.Body.String())
	}
	var packed struct {
		Content string `json:"content"`
		Hits    []any  `json:"hits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &packed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(packed.Content, secretVal) {
		t.Fatal("pack leaked secret value")
	}
	if len(packed.Hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(packed.Hits))
	}

	// Export without overwrite returns 409 Conflict.
	rec = post("/api/export", map[string]any{
		"mode":      "bundle",
		"root":      srcDir,
		"files":     []string{"main.go"},
		"outputDir": outDir,
		"filename":  "out.md",
		"overwrite": false,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d %s", rec.Code, rec.Body.String())
	}
	raw, _ := os.ReadFile(existing)
	if string(raw) != "keep me" {
		t.Fatal("existing file modified despite 409")
	}

	// Export with explicit overwrite succeeds.
	rec = post("/api/export", map[string]any{
		"mode":      "bundle",
		"root":      srcDir,
		"files":     []string{"main.go"},
		"outputDir": outDir,
		"filename":  "out.md",
		"overwrite": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on overwrite=true, got %d %s", rec.Code, rec.Body.String())
	}
	raw, _ = os.ReadFile(existing)
	if strings.Contains(string(raw), secretVal) {
		t.Fatal("exported file leaked secret")
	}

	// Unknown field rejected.
	rec = post("/api/scan", map[string]any{"root": srcDir, "bogus": 1})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown field, got %d", rec.Code)
	}
}
