package core

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	DefaultMaxFileBytes int64 = 512 * 1024 // 512 KiB
	DefaultMaxFiles           = 10000
	sniffBytes                = 8192
)

// DefaultSkippedDirs are skipped automatically when SkipDefaultDirs is enabled.
var DefaultSkippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"dist":         true,
	".next":        true,
	"target":       true,
	".venv":        true,
}

// DefaultLockfiles are common lockfiles skipped when SkipLockfiles is enabled.
var DefaultLockfiles = map[string]bool{
	"package-lock.json": true,
	"pnpm-lock.yaml":    true,
	"yarn.lock":         true,
	"bun.lock":          true,
	"bun.lockb":         true,
	"cargo.lock":        true,
	"go.sum":            true,
	"poetry.lock":       true,
	"uv.lock":           true,
	"gemfile.lock":      true,
	"composer.lock":     true,
	"pipfile.lock":      true,
	"mix.lock":          true,
	"flake.lock":        true,
}

var binaryExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".ico": true, ".bmp": true, ".tiff": true, ".avif": true,
	".mp3": true, ".wav": true, ".ogg": true, ".flac": true, ".mp4": true,
	".mov": true, ".avi": true, ".webm": true, ".mkv": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".pdf": true, ".zip": true, ".tar": true, ".gz": true, ".bz2": true,
	".xz": true, ".7z": true, ".rar": true, ".zst": true,
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".bin": true,
	".class": true, ".jar": true, ".pyc": true, ".pyo": true, ".wasm": true,
	".sqlite": true, ".db": true, ".o": true, ".a": true, ".obj": true,
}

// ScanOptions controls how ScanDirectory filters files.
type ScanOptions struct {
	Root             string `json:"root"`
	RespectGitignore bool   `json:"respectGitignore"`
	SkipDefaultDirs  bool   `json:"skipDefaultDirs"`
	SkipLockfiles    bool   `json:"skipLockfiles"`
	SkipHidden       bool   `json:"skipHidden"`
	MaxFileBytes     int64  `json:"maxFileBytes"`
	MaxFiles         int    `json:"maxFiles"`
}

// DefaultScanOptions returns sensible read-only scan defaults.
func DefaultScanOptions(root string) ScanOptions {
	return ScanOptions{
		Root:             root,
		RespectGitignore: true,
		SkipDefaultDirs:  true,
		SkipLockfiles:    true,
		SkipHidden:       false,
		MaxFileBytes:     DefaultMaxFileBytes,
		MaxFiles:         DefaultMaxFiles,
	}
}

// FileEntry holds metadata for a single included file.
type FileEntry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	TokensEst int    `json:"tokensEst"`
	Ext       string `json:"ext"`
}

// ScanStats summarizes skipped entries and totals for the scan.
type ScanStats struct {
	TotalFiles        int   `json:"totalFiles"`
	TotalBytes        int64 `json:"totalBytes"`
	TotalTokensEst    int   `json:"totalTokensEst"`
	SkippedIgnored    int   `json:"skippedIgnored"`
	SkippedDefaultDir int   `json:"skippedDefaultDir"`
	SkippedLockfile   int   `json:"skippedLockfile"`
	SkippedBinary     int   `json:"skippedBinary"`
	SkippedOversize   int   `json:"skippedOversize"`
	SkippedHidden     int   `json:"skippedHidden"`
	SkippedSymlink    int   `json:"skippedSymlink"`
	Truncated         bool  `json:"truncated"`
}

// ScanResult is the output of ScanDirectory.
type ScanResult struct {
	Root  string      `json:"root"`
	Files []FileEntry `json:"files"`
	Stats ScanStats   `json:"stats"`
}

// EstimateTokens estimates token count as ~4 characters/bytes per token.
func EstimateTokens(byteLen int64) int {
	if byteLen <= 0 {
		return 0
	}
	return int((byteLen + 3) / 4)
}

// ScanDirectory walks opts.Root strictly read-only and returns deterministic file metadata.
func ScanDirectory(opts ScanOptions) (ScanResult, error) {
	if strings.TrimSpace(opts.Root) == "" {
		return ScanResult{}, errors.New("directory path is required")
	}
	absRoot, err := filepath.Abs(opts.Root)
	if err != nil {
		return ScanResult{}, fmt.Errorf("resolve directory: %w", err)
	}
	cleanRoot := filepath.Clean(absRoot)
	info, err := os.Stat(cleanRoot)
	if err != nil {
		return ScanResult{}, err
	}
	if !info.IsDir() {
		return ScanResult{}, errors.New("path is not a directory")
	}

	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFileBytes
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}

	result := ScanResult{
		Root:  cleanRoot,
		Files: []FileEntry{},
	}

	var rootMatcher ignoreMatcher
	var rootPrefix []string
	if opts.RespectGitignore {
		rootMatcher, rootPrefix, err = loadAncestorIgnoreRules(cleanRoot)
		if err != nil {
			return ScanResult{}, fmt.Errorf("read gitignore: %w", err)
		}
	}

	var walk func(dir string, relParts []string, matcher ignoreMatcher) error
	walk = func(dir string, relParts []string, matcher ignoreMatcher) error {
		if opts.RespectGitignore {
			depth := len(rootPrefix) + len(relParts)
			var igErr error
			matcher, igErr = matcher.withDirRules(dir, depth)
			if igErr != nil {
				return igErr
			}
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return nil
			}
			return err
		}

		for _, entry := range entries {
			if len(result.Files) >= maxFiles {
				result.Stats.Truncated = true
				return nil
			}

			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 {
				result.Stats.SkippedSymlink++
				continue
			}

			lower := strings.ToLower(name)
			if entry.IsDir() {
				if name == ".git" || (opts.SkipDefaultDirs && DefaultSkippedDirs[lower]) {
					result.Stats.SkippedDefaultDir++
					continue
				}
				if opts.SkipHidden && strings.HasPrefix(name, ".") {
					result.Stats.SkippedHidden++
					continue
				}
				nextRel := append(append([]string{}, relParts...), name)
				if opts.RespectGitignore {
					fullParts := append(append([]string{}, rootPrefix...), nextRel...)
					if matcher.isIgnored(fullParts, true) {
						result.Stats.SkippedIgnored++
						continue
					}
				}
				if err := walk(filepath.Join(dir, name), nextRel, matcher); err != nil {
					return err
				}
				continue
			}

			if opts.SkipHidden && strings.HasPrefix(name, ".") {
				result.Stats.SkippedHidden++
				continue
			}
			if opts.SkipLockfiles && DefaultLockfiles[lower] {
				result.Stats.SkippedLockfile++
				continue
			}

			nextRel := append(append([]string{}, relParts...), name)
			if opts.RespectGitignore {
				fullParts := append(append([]string{}, rootPrefix...), nextRel...)
				if matcher.isIgnored(fullParts, false) {
					result.Stats.SkippedIgnored++
					continue
				}
			}

			fullPath := filepath.Join(dir, name)
			fi, err := entry.Info()
			if err != nil {
				continue
			}
			if !fi.Mode().IsRegular() {
				continue
			}
			size := fi.Size()
			if size > maxBytes {
				result.Stats.SkippedOversize++
				continue
			}

			ext := strings.ToLower(filepath.Ext(name))
			if binaryExtensions[ext] {
				result.Stats.SkippedBinary++
				continue
			}

			binary, err := isBinaryFile(fullPath, size)
			if err != nil {
				continue
			}
			if binary {
				result.Stats.SkippedBinary++
				continue
			}

			relSlash := strings.Join(nextRel, "/")
			tokens := EstimateTokens(size)
			result.Files = append(result.Files, FileEntry{
				Path:      relSlash,
				SizeBytes: size,
				TokensEst: tokens,
				Ext:       ext,
			})
			result.Stats.TotalFiles++
			result.Stats.TotalBytes += size
			result.Stats.TotalTokensEst += tokens
		}
		return nil
	}

	if err := walk(cleanRoot, nil, rootMatcher); err != nil {
		return ScanResult{}, err
	}

	slices.SortFunc(result.Files, func(a, b FileEntry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return result, nil
}

// ReadFileSafe validates relPath stays inside root, rejects symlinks/binaries/oversize files,
// and returns the UTF-8 file text strictly read-only.
func ReadFileSafe(root, relPath string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFileBytes
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	cleanRoot := filepath.Clean(absRoot)

	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("empty file path")
	}
	nativeRel := filepath.FromSlash(relPath)
	if filepath.IsAbs(nativeRel) {
		return "", errors.New("absolute file paths are not allowed")
	}
	candidate := filepath.Clean(filepath.Join(cleanRoot, nativeRel))
	relCheck, err := filepath.Rel(cleanRoot, candidate)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes project directory")
	}

	// Reject symlinks anywhere along the relative path.
	cursor := cleanRoot
	for _, part := range strings.Split(relCheck, string(filepath.Separator)) {
		cursor = filepath.Join(cursor, part)
		linfo, err := os.Lstat(cursor)
		if err != nil {
			return "", err
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlinks are not allowed")
		}
	}

	info, err := os.Stat(candidate)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if info.Size() > maxBytes {
		return "", fmt.Errorf("file exceeds size limit (%d bytes)", maxBytes)
	}

	data, err := os.ReadFile(candidate)
	if err != nil {
		return "", err
	}
	if isBinaryBytes(data) {
		return "", errors.New("binary files are skipped")
	}
	return string(data), nil
}

func isBinaryFile(path string, size int64) (bool, error) {
	if size == 0 {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	n := int64(sniffBytes)
	if size < n {
		n = size
	}
	buf := make([]byte, n)
	readN, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	return isBinaryBytes(buf[:readN]), nil
}

func isBinaryBytes(buf []byte) bool {
	if len(buf) == 0 {
		return false
	}
	sample := buf
	if len(sample) > sniffBytes {
		sample = sample[:sniffBytes]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	mime := http.DetectContentType(sample)
	switch {
	case strings.HasPrefix(mime, "image/"),
		strings.HasPrefix(mime, "audio/"),
		strings.HasPrefix(mime, "video/"),
		strings.HasPrefix(mime, "font/"),
		strings.HasPrefix(mime, "application/pdf"),
		strings.HasPrefix(mime, "application/zip"),
		strings.HasPrefix(mime, "application/x-gzip"),
		strings.HasPrefix(mime, "application/x-rar"),
		strings.HasPrefix(mime, "application/wasm"):
		return true
	}
	// Trim up to 3 trailing bytes in case the sniff buffer cut mid-UTF-8 rune.
	check := sample
	if len(buf) > sniffBytes {
		for cut := 0; cut < 3 && len(check) > 0 && !utf8.Valid(check); cut++ {
			check = check[:len(check)-1]
		}
	}
	return !utf8.Valid(check)
}
