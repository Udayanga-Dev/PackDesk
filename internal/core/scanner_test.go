package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanDirectoryFilters(t *testing.T) {
	root := t.TempDir()

	writeTestFile(t, root, ".gitignore", []byte("*.log\n!keep.log\nlogs/\n"))
	writeTestFile(t, root, "main.go", []byte("package main\nfunc main() {}\n"))
	writeTestFile(t, root, "sub/.gitignore", []byte("secret.txt\n"))
	writeTestFile(t, root, "sub/app.ts", []byte("export const x = 1;\n"))
	writeTestFile(t, root, "sub/secret.txt", []byte("ignored nested"))
	writeTestFile(t, root, "debug.log", []byte("ignored log"))
	writeTestFile(t, root, "keep.log", []byte("kept log"))
	writeTestFile(t, root, "logs/today.txt", []byte("ignored dir"))
	writeTestFile(t, root, ".git/HEAD", []byte("ref: refs/heads/main\n"))
	writeTestFile(t, root, "node_modules/pkg/index.js", []byte("module.exports = {};"))
	writeTestFile(t, root, "dist/bundle.js", []byte("console.log(1);"))
	writeTestFile(t, root, "package-lock.json", []byte(`{"lockfileVersion": 3}`))
	writeTestFile(t, root, "go.sum", []byte("example.com v1.0.0 h1:abc\n"))
	writeTestFile(t, root, "binary.dat", []byte{0x41, 0x00, 0x42, 0x43})
	writeTestFile(t, root, "image.png", []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a})
	writeTestFile(t, root, "big.txt", []byte(strings.Repeat("a", 200)))

	opts := DefaultScanOptions(root)
	opts.MaxFileBytes = 100
	res, err := ScanDirectory(opts)
	if err != nil {
		t.Fatalf("ScanDirectory failed: %v", err)
	}

	var got []string
	for _, f := range res.Files {
		got = append(got, f.Path)
	}
	want := []string{".gitignore", "keep.log", "main.go", "sub/.gitignore", "sub/app.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("got files %v, want %v", got, want)
	}
	if res.Stats.SkippedIgnored < 3 {
		t.Errorf("expected at least 3 ignored entries, got %d", res.Stats.SkippedIgnored)
	}
	if res.Stats.SkippedDefaultDir < 3 {
		t.Errorf("expected at least 3 default-skipped dirs (.git, node_modules, dist), got %d", res.Stats.SkippedDefaultDir)
	}
	if res.Stats.SkippedLockfile != 2 {
		t.Errorf("expected 2 skipped lockfiles, got %d", res.Stats.SkippedLockfile)
	}
	if res.Stats.SkippedBinary != 2 {
		t.Errorf("expected 2 skipped binary files, got %d", res.Stats.SkippedBinary)
	}
	if res.Stats.SkippedOversize != 1 {
		t.Errorf("expected 1 skipped oversize file, got %d", res.Stats.SkippedOversize)
	}
	if res.Stats.TotalTokensEst != EstimateTokens(res.Files[0].SizeBytes)+EstimateTokens(res.Files[1].SizeBytes)+EstimateTokens(res.Files[2].SizeBytes)+EstimateTokens(res.Files[3].SizeBytes)+EstimateTokens(res.Files[4].SizeBytes) {
		t.Errorf("unexpected total token estimate: %d", res.Stats.TotalTokensEst)
	}

	// Toggling skip lockfiles includes lockfiles again.
	opts.SkipLockfiles = false
	res2, err := ScanDirectory(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res2.Files, func(f FileEntry) bool { return f.Path == "package-lock.json" }) {
		t.Errorf("expected package-lock.json when SkipLockfiles=false")
	}
}

func TestReadFileSafeRejectsTraversalAndBinary(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "ok.txt", []byte("hello"))
	writeTestFile(t, root, "bin.txt", []byte{1, 2, 0, 3})

	got, err := ReadFileSafe(root, "ok.txt", 1024)
	if err != nil || got != "hello" {
		t.Fatalf("expected ok.txt content, got %q err=%v", got, err)
	}
	if _, err := ReadFileSafe(root, "../escape.txt", 1024); err == nil {
		t.Fatal("expected traversal error")
	}
	if _, err := ReadFileSafe(root, root+"/ok.txt", 1024); err == nil {
		t.Fatal("expected absolute path error")
	}
	if _, err := ReadFileSafe(root, "bin.txt", 1024); err == nil {
		t.Fatal("expected binary file error")
	}
}
