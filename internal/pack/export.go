package pack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OverwriteConflictError is returned when writing would replace existing files without confirmation.
type OverwriteConflictError struct {
	Existing []string
}

func (e *OverwriteConflictError) Error() string {
	return fmt.Sprintf("destination file(s) already exist: %s", strings.Join(e.Existing, ", "))
}

// ExportFile represents one file to be written to an output directory.
type ExportFile struct {
	Filename string
	Content  string
}

// ExportResult reports what was written.
type ExportResult struct {
	OutputDir string   `json:"outputDir"`
	Written   []string `json:"written"`
	Bytes     int64    `json:"bytes"`
}

// WriteExportFiles writes files into outputDir only after validating filenames
// and confirming overwrite if any destination file already exists.
func WriteExportFiles(outputDir string, files []ExportFile, overwrite bool) (ExportResult, error) {
	if strings.TrimSpace(outputDir) == "" {
		return ExportResult{}, errors.New("output directory is required")
	}
	if len(files) == 0 {
		return ExportResult{}, errors.New("no files to export")
	}

	absDir, err := filepath.Abs(outputDir)
	if err != nil {
		return ExportResult{}, fmt.Errorf("resolve output directory: %w", err)
	}
	cleanDir := filepath.Clean(absDir)
	info, err := os.Stat(cleanDir)
	if err != nil {
		return ExportResult{}, fmt.Errorf("output directory unavailable: %w", err)
	}
	if !info.IsDir() {
		return ExportResult{}, errors.New("output path is not a directory")
	}

	type target struct {
		name string
		full string
		data []byte
	}
	targets := make([]target, 0, len(files))
	var existing []string

	for _, f := range files {
		name, err := ValidateExportFilename(f.Filename)
		if err != nil {
			return ExportResult{}, err
		}
		full := filepath.Join(cleanDir, name)
		if _, err := os.Lstat(full); err == nil {
			existing = append(existing, name)
		} else if !os.IsNotExist(err) {
			return ExportResult{}, err
		}
		targets = append(targets, target{name: name, full: full, data: []byte(f.Content)})
	}

	if len(existing) > 0 && !overwrite {
		return ExportResult{}, &OverwriteConflictError{Existing: existing}
	}

	written := make([]string, 0, len(targets))
	var total int64
	for _, t := range targets {
		if err := os.WriteFile(t.full, t.data, 0o644); err != nil {
			return ExportResult{OutputDir: cleanDir, Written: written, Bytes: total}, err
		}
		written = append(written, t.full)
		total += int64(len(t.data))
	}

	return ExportResult{
		OutputDir: cleanDir,
		Written:   written,
		Bytes:     total,
	}, nil
}

// ValidateExportFilename accepts only simple single-segment Markdown filenames.
func ValidateExportFilename(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("filename is required")
	}
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." || strings.Contains(name, "..") {
		return "", errors.New("filename must not contain path separators or '..'")
	}
	if strings.ContainsRune(name, 0) {
		return "", errors.New("filename contains invalid character")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".md") {
		name += ".md"
	}
	return name, nil
}
