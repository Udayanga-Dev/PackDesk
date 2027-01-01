package pack

import (
	"fmt"
	"path/filepath"
	"strings"

	"packdesk/internal/core"
)

const (
	DefaultChunkBytes int64 = 32 * 1024
	MinChunkBytes     int64 = 512
)

// ChunkRequest configures splitting a context bundle into bounded Markdown parts.
type ChunkRequest struct {
	Root           string   `json:"root"`
	Files          []string `json:"files"`
	MaxBytes       int64    `json:"maxBytes"`
	MaxTokens      int      `json:"maxTokens"`
	Prefix         string   `json:"prefix"`
	Redact         bool     `json:"redact"`
	IncludePreview bool     `json:"includePreview"`
	MaxFileBytes   int64    `json:"maxFileBytes"`
}

type chunkDraft struct {
	files []string
	body  strings.Builder
}

// BuildChunks splits the selected files into deterministic Markdown chunks bounded
// by maxBytes (or maxTokens * 4). Files stay whole when they fit; oversized files
// are split on safe line boundaries with balanced fences.
func BuildChunks(req ChunkRequest) (PackOutput, error) {
	budget := req.MaxBytes
	if req.MaxTokens > 0 {
		budget = int64(req.MaxTokens) * 4
	}
	if budget <= 0 {
		budget = DefaultChunkBytes
	}
	if budget < MinChunkBytes {
		budget = MinChunkBytes
	}

	prefix := sanitizeChunkPrefix(req.Prefix)
	files, hits, comparisons, warnings, err := loadPreparedFiles(req.Root, req.Files, req.Redact, req.IncludePreview, req.MaxFileBytes)
	if err != nil {
		return PackOutput{}, err
	}

	// Reserve headroom for the per-part header written once total part count is known.
	const headerReserve = 240
	bodyBudget := budget - headerReserve
	if bodyBudget < 200 {
		bodyBudget = budget / 2
	}

	var drafts []chunkDraft
	var current chunkDraft
	flush := func() {
		if current.body.Len() == 0 {
			return
		}
		drafts = append(drafts, current)
		current = chunkDraft{}
	}

	addUnique := func(list []string, p string) []string {
		for _, existing := range list {
			if existing == p {
				return list
			}
		}
		return append(list, p)
	}

	for _, f := range files {
		var sec strings.Builder
		writeFileSection(&sec, f.path, f.lang, f.content)
		secStr := sec.String()

		if int64(len(secStr)) <= bodyBudget {
			if current.body.Len() > 0 && int64(current.body.Len()+len(secStr)) > bodyBudget {
				flush()
			}
			current.body.WriteString(secStr)
			current.files = addUnique(current.files, f.path)
			continue
		}

		// File exceeds one chunk budget: flush current draft and split on line boundaries.
		flush()
		parts := splitFileByLines(f, bodyBudget)
		for _, part := range parts {
			drafts = append(drafts, chunkDraft{
				files: []string{f.path},
				body:  part,
			})
		}
	}
	flush()

	if len(drafts) == 0 {
		drafts = append(drafts, chunkDraft{})
	}

	projectName := filepath.Base(filepath.Clean(req.Root))
	totalParts := len(drafts)
	chunks := make([]ChunkPart, 0, totalParts)
	var allPaths []string
	for _, f := range files {
		allPaths = append(allPaths, f.path)
	}

	var totalBytes int64
	var combined strings.Builder
	for i, d := range drafts {
		idx := i + 1
		filename := fmt.Sprintf("%s-part-%02d.md", prefix, idx)
		var out strings.Builder
		fmt.Fprintf(&out, "# Context Chunk %d/%d — %s\n\n", idx, totalParts, projectName)
		if len(d.files) > 0 {
			fmt.Fprintf(&out, "- Files: %s\n", strings.Join(d.files, ", "))
		}
		if req.Redact {
			out.WriteString("- Redaction: enabled\n")
		} else {
			out.WriteString("- Redaction: disabled\n")
		}
		out.WriteString(d.body.String())

		text := out.String()
		sz := int64(len(text))
		totalBytes += sz
		chunks = append(chunks, ChunkPart{
			Index:     idx,
			Filename:  filename,
			Content:   text,
			Bytes:     sz,
			TokensEst: core.EstimateTokens(sz),
			Files:     d.files,
		})
		if i > 0 {
			combined.WriteString("\n---\n\n")
		}
		combined.WriteString(text)
	}

	return PackOutput{
		Mode:            "chunk",
		Content:         combined.String(),
		Files:           allPaths,
		TotalBytes:      totalBytes,
		TokensEst:       core.EstimateTokens(totalBytes),
		Redacted:        req.Redact,
		Hits:            hits,
		LineComparisons: comparisons,
		Chunks:          chunks,
		Warnings:        warnings,
	}, nil
}

func splitFileByLines(f preparedFile, bodyBudget int64) []strings.Builder {
	fence := FenceForContent(f.content)
	overhead := int64(len(f.path) + len(f.lang) + len(fence)*2 + 40)
	chunkContentBudget := bodyBudget - overhead
	if chunkContentBudget < 64 {
		chunkContentBudget = 64
	}

	lines := strings.SplitAfter(f.content, "\n")
	var slicesText []string
	var cur strings.Builder

	for _, line := range lines {
		if int64(len(line)) > chunkContentBudget {
			if cur.Len() > 0 {
				slicesText = append(slicesText, cur.String())
				cur.Reset()
			}
			for _, piece := range splitLongLine(line, int(chunkContentBudget)) {
				slicesText = append(slicesText, piece)
			}
			continue
		}
		if cur.Len() > 0 && int64(cur.Len()+len(line)) > chunkContentBudget {
			slicesText = append(slicesText, cur.String())
			cur.Reset()
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		slicesText = append(slicesText, cur.String())
	}
	if len(slicesText) == 0 {
		slicesText = []string{""}
	}

	builders := make([]strings.Builder, 0, len(slicesText))
	total := len(slicesText)
	for i, slice := range slicesText {
		var b strings.Builder
		partFence := FenceForContent(slice)
		fmt.Fprintf(&b, "\n### `%s` (part %d/%d)\n\n%s%s\n%s", f.path, i+1, total, partFence, f.lang, slice)
		if len(slice) > 0 && !strings.HasSuffix(slice, "\n") {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s\n", partFence)
		builders = append(builders, b)
	}
	return builders
}

func splitLongLine(s string, maxBytes int) []string {
	if maxBytes <= 0 {
		maxBytes = 64
	}
	var out []string
	start := 0
	curLen := 0
	for i := range s {
		if i > start && i-start > maxBytes {
			out = append(out, s[start:i])
			start = i
		}
		curLen = len(s) - start
	}
	if curLen > 0 {
		out = append(out, s[start:])
	}
	return out
}

func sanitizeChunkPrefix(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, ".md")
	if raw == "" {
		return "packdesk-bundle"
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-_")
	if res == "" {
		return "packdesk-bundle"
	}
	return res
}
