package pack

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"packdesk/internal/core"
)

func mustWrite(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFenceForContentAndBundleDeterminism(t *testing.T) {
	md := "Example:\n```go\nfmt.Println(1)\n```\nAnd ```` nested ````.\n"
	fence := FenceForContent(md)
	if len(fence) != 5 {
		t.Fatalf("expected 5-backtick fence, got %q", fence)
	}

	root := t.TempDir()
	fakeToken := "ghp_" + "99887766554433221100aabb"
	mustWrite(t, root, "z.md", md)
	mustWrite(t, root, "a.env", "GITHUB_TOKEN="+fakeToken+"\n")

	out1, err := BuildBundle(BundleRequest{
		Root:        root,
		Files:       []string{"z.md", "a.env", "a.env"},
		Redact:      true,
		IncludeTree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	out2, err := BuildBundle(BundleRequest{
		Root:        root,
		Files:       []string{"a.env", "z.md"},
		Redact:      true,
		IncludeTree: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if out1.Content != out2.Content {
		t.Fatal("expected deterministic bundle output regardless of input order")
	}
	if !slices.Equal(out1.Files, []string{"a.env", "z.md"}) {
		t.Fatalf("unexpected files list: %v", out1.Files)
	}
	if strings.Contains(out1.Content, fakeToken) {
		t.Fatal("bundle output leaked secret token")
	}
	if len(out1.Hits) != 1 {
		t.Fatalf("expected 1 redaction hit, got %d", len(out1.Hits))
	}
	if !strings.Contains(out1.Content, "`````markdown") {
		t.Fatalf("expected escaped markdown fence in bundle:\n%s", out1.Content)
	}
	if !strings.Contains(out1.Content, "├── a.env") || !strings.Contains(out1.Content, "└── z.md") {
		t.Fatalf("expected file tree in bundle:\n%s", out1.Content)
	}
}

func TestDiffPackNonGitAndGitRepo(t *testing.T) {
	ctx := context.Background()

	// Non-git folder must return gracefully without error.
	nonGit := t.TempDir()
	info := DetectGitRepo(ctx, nonGit)
	if info.IsGit {
		t.Fatal("expected non-git folder to report IsGit=false")
	}
	res, err := BuildDiffPack(ctx, DiffRequest{Root: nonGit, Scope: "unstaged", Redact: true})
	if err != nil {
		t.Fatalf("expected no error for non-git folder, got %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected warning for non-git folder")
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	mustWrite(t, repo, "app.env", "DB_PASSWORD=initialplaceholder\n")
	run("add", "app.env")
	run("commit", "-m", "initial")

	// Reject option-like base ref safely.
	if _, err := BuildDiffPack(ctx, DiffRequest{Root: repo, Scope: "base", BaseRef: "--output=evil"}); err == nil {
		t.Fatal("expected option-like ref to be rejected")
	}

	secretPass := "Pr0dPassWord_2027!"
	mustWrite(t, repo, "app.env", "DB_PASSWORD="+secretPass+"\n")

	diffRes, err := BuildDiffPack(ctx, DiffRequest{
		Root:           repo,
		Scope:          "unstaged",
		IncludeContext: true,
		Redact:         true,
		IncludePreview: true,
	})
	if err != nil {
		t.Fatalf("BuildDiffPack failed: %v", err)
	}
	if strings.Contains(diffRes.Content, secretPass) {
		t.Fatal("diff pack leaked secret password")
	}
	if !strings.Contains(diffRes.Content, core.PlaceholderSecret) {
		t.Fatalf("expected placeholder in diff output:\n%s", diffRes.Content)
	}
	if !slices.Equal(diffRes.Files, []string{"app.env"}) {
		t.Fatalf("expected touched file app.env, got %v", diffRes.Files)
	}
	if len(diffRes.LineComparisons) == 0 {
		t.Fatal("expected line comparisons when IncludePreview=true")
	}

	// Staged diff should be empty before git add.
	stagedEmpty, err := BuildDiffPack(ctx, DiffRequest{Root: repo, Scope: "staged", Redact: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(stagedEmpty.Files) != 0 {
		t.Fatalf("expected 0 staged files, got %v", stagedEmpty.Files)
	}

	// Stage and check staged diff redacts too.
	run("add", "app.env")
	staged, err := BuildDiffPack(ctx, DiffRequest{Root: repo, Scope: "staged", Redact: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(staged.Content, secretPass) {
		t.Fatal("staged diff leaked secret password")
	}
	if !slices.Equal(staged.Files, []string{"app.env"}) {
		t.Fatalf("expected staged file app.env, got %v", staged.Files)
	}

	// Base ref diff against HEAD.
	baseRes, err := BuildDiffPack(ctx, DiffRequest{Root: repo, Scope: "base", BaseRef: "HEAD", Redact: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(baseRes.Content, secretPass) {
		t.Fatal("base ref diff leaked secret password")
	}
}

func TestBuildChunksBoundsAndRedaction(t *testing.T) {
	root := t.TempDir()
	fakeKey := "AKIA" + "IOSFODNN7EXAMPLE"
	var big strings.Builder
	for i := 0; i < 40; i++ {
		big.WriteString("line content for chunk boundary testing number\n")
	}
	mustWrite(t, root, "a.go", "package a\n// "+strings.Repeat("x", 120)+"\n")
	mustWrite(t, root, "b.env", "AWS_KEY="+fakeKey+"\n")
	mustWrite(t, root, "c.txt", big.String())

	out, err := BuildChunks(ChunkRequest{
		Root:     root,
		Files:    []string{"a.go", "b.env", "c.txt"},
		MaxBytes: 700,
		Prefix:   "review bundle",
		Redact:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Chunks) < 3 {
		t.Fatalf("expected at least 3 chunks, got %d", len(out.Chunks))
	}
	for _, ch := range out.Chunks {
		if ch.Bytes > 760 { // small allowance for long header filenames/rounding
			t.Errorf("chunk %s exceeded budget: %d bytes", ch.Filename, ch.Bytes)
		}
		if strings.Contains(ch.Content, fakeKey) {
			t.Errorf("chunk %s leaked secret key", ch.Filename)
		}
		if strings.Count(ch.Content, "```")%2 != 0 {
			t.Errorf("chunk %s has unbalanced code fences:\n%s", ch.Filename, ch.Content)
		}
	}
	if out.Chunks[0].Filename != "review-bundle-part-01.md" {
		t.Errorf("unexpected first chunk filename: %s", out.Chunks[0].Filename)
	}
}

func TestWriteExportFilesOverwriteGuard(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "bundle.md")
	if err := os.WriteFile(existing, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := WriteExportFiles(dir, []ExportFile{{Filename: "bundle.md", Content: "new"}}, false)
	var conflict *OverwriteConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected OverwriteConflictError, got %v", err)
	}
	if !slices.Equal(conflict.Existing, []string{"bundle.md"}) {
		t.Fatalf("unexpected conflict list: %v", conflict.Existing)
	}
	raw, _ := os.ReadFile(existing)
	if string(raw) != "original" {
		t.Fatal("existing file was modified without overwrite confirmation")
	}

	if _, err := WriteExportFiles(dir, []ExportFile{{Filename: "../evil.md", Content: "x"}}, true); err == nil {
		t.Fatal("expected traversal filename rejection")
	}

	res, err := WriteExportFiles(dir, []ExportFile{{Filename: "bundle.md", Content: "new"}}, true)
	if err != nil {
		t.Fatalf("expected overwrite=true to succeed, got %v", err)
	}
	if len(res.Written) != 1 {
		t.Fatalf("expected 1 written file, got %v", res.Written)
	}
	raw, _ = os.ReadFile(existing)
	if string(raw) != "new" {
		t.Fatalf("expected overwritten content, got %q", string(raw))
	}
}
