package pack

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"packdesk/internal/core"
)

// BundleRequest configures a context bundle export.
type BundleRequest struct {
	Root           string   `json:"root"`
	Files          []string `json:"files"`
	Redact         bool     `json:"redact"`
	IncludeTree    bool     `json:"includeTree"`
	IncludePreview bool     `json:"includePreview"`
	MaxFileBytes   int64    `json:"maxFileBytes"`
}

// LineComparison pairs a redacted line with its original local line for explicit UI inspection.
// This struct is never logged and never written to exported Markdown files.
type LineComparison struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Rule     string `json:"rule"`
	Original string `json:"original"`
	Redacted string `json:"redacted"`
}

// ChunkPart represents a single generated Markdown chunk file.
type ChunkPart struct {
	Index     int      `json:"index"`
	Filename  string   `json:"filename"`
	Content   string   `json:"content"`
	Bytes     int64    `json:"bytes"`
	TokensEst int      `json:"tokensEst"`
	Files     []string `json:"files"`
}

// PackOutput is the unified result returned by bundle, diff, and chunk builders.
type PackOutput struct {
	Mode            string              `json:"mode"`
	Content         string              `json:"content"`
	Files           []string            `json:"files"`
	TotalBytes      int64               `json:"totalBytes"`
	TokensEst       int                 `json:"tokensEst"`
	Redacted        bool                `json:"redacted"`
	Hits            []core.RedactionHit `json:"hits"`
	LineComparisons []LineComparison    `json:"lineComparisons,omitempty"`
	Chunks          []ChunkPart         `json:"chunks,omitempty"`
	Warnings        []string            `json:"warnings,omitempty"`
	DiffScope       string              `json:"diffScope,omitempty"`
	BaseRef         string              `json:"baseRef,omitempty"`
}

type preparedFile struct {
	path     string
	lang     string
	content  string
	rawBytes int64
}

var langByExt = map[string]string{
	".go":     "go",
	".js":     "javascript",
	".mjs":    "javascript",
	".cjs":    "javascript",
	".jsx":    "jsx",
	".ts":     "typescript",
	".mts":    "typescript",
	".cts":    "typescript",
	".tsx":    "tsx",
	".py":     "python",
	".rb":     "ruby",
	".rs":     "rust",
	".java":   "java",
	".kt":     "kotlin",
	".cs":     "csharp",
	".c":      "c",
	".h":      "c",
	".cc":     "cpp",
	".cpp":    "cpp",
	".hpp":    "cpp",
	".swift":  "swift",
	".php":    "php",
	".sh":     "bash",
	".bash":   "bash",
	".zsh":    "zsh",
	".ps1":    "powershell",
	".json":   "json",
	".jsonc":  "jsonc",
	".yaml":   "yaml",
	".yml":    "yaml",
	".toml":   "toml",
	".ini":    "ini",
	".xml":    "xml",
	".html":   "html",
	".htm":    "html",
	".css":    "css",
	".scss":   "scss",
	".sql":    "sql",
	".md":     "markdown",
	".mdx":    "markdown",
	".txt":    "text",
	".env":    "dotenv",
	".proto":  "protobuf",
	".tf":     "hcl",
	".svelte": "svelte",
	".vue":    "vue",
	".diff":   "diff",
	".patch":  "diff",
}

// LanguageForPath returns a Markdown code fence language tag for relPath.
func LanguageForPath(relPath string) string {
	base := strings.ToLower(filepath.Base(relPath))
	switch base {
	case "dockerfile":
		return "dockerfile"
	case "makefile":
		return "makefile"
	case ".env", ".env.example", ".env.local":
		return "dotenv"
	case ".gitignore", ".dockerignore":
		return "gitignore"
	}
	ext := strings.ToLower(filepath.Ext(base))
	if lang, ok := langByExt[ext]; ok {
		return lang
	}
	if strings.HasPrefix(base, ".env.") {
		return "dotenv"
	}
	return ""
}

// FenceForContent returns a backtick fence strictly longer than any contiguous
// run of backticks present in content, with a minimum length of 3.
func FenceForContent(content string) string {
	maxRun := 0
	run := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	fenceLen := 3
	if maxRun >= fenceLen {
		fenceLen = maxRun + 1
	}
	return strings.Repeat("`", fenceLen)
}

// BuildTreeHeader renders a deterministic tree outline for slash-separated relative paths.
func BuildTreeHeader(paths []string) string {
	if len(paths) == 0 {
		return "(no files)"
	}
	type node struct {
		name     string
		children map[string]*node
		isFile   bool
	}
	root := &node{children: map[string]*node{}}
	for _, p := range paths {
		parts := strings.Split(strings.Trim(p, "/"), "/")
		cur := root
		for i, part := range parts {
			if part == "" {
				continue
			}
			child, ok := cur.children[part]
			if !ok {
				child = &node{name: part, children: map[string]*node{}}
				cur.children[part] = child
			}
			if i == len(parts)-1 {
				child.isFile = true
			}
			cur = child
		}
	}

	var b strings.Builder
	var render func(n *node, prefix string)
	render = func(n *node, prefix string) {
		names := make([]string, 0, len(n.children))
		for name := range n.children {
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool {
			ci, cj := n.children[names[i]], n.children[names[j]]
			di, dj := !ci.isFile && len(ci.children) > 0, !cj.isFile && len(cj.children) > 0
			if di != dj {
				return di
			}
			return names[i] < names[j]
		})
		for i, name := range names {
			child := n.children[name]
			last := i == len(names)-1
			connector := "├── "
			nextPrefix := prefix + "│   "
			if last {
				connector = "└── "
				nextPrefix = prefix + "    "
			}
			b.WriteString(prefix)
			b.WriteString(connector)
			b.WriteString(name)
			if len(child.children) > 0 {
				b.WriteByte('/')
			}
			b.WriteByte('\n')
			if len(child.children) > 0 {
				render(child, nextPrefix)
			}
		}
	}
	render(root, "")
	return strings.TrimRight(b.String(), "\n")
}

// BuildBundle packs the selected files into one deterministic Markdown document.
func BuildBundle(req BundleRequest) (PackOutput, error) {
	files, hits, comparisons, warnings, err := loadPreparedFiles(req.Root, req.Files, req.Redact, req.IncludePreview, req.MaxFileBytes)
	if err != nil {
		return PackOutput{}, err
	}

	paths := make([]string, len(files))
	var rawTotal int64
	for i, f := range files {
		paths[i] = f.path
		rawTotal += int64(len(f.content))
	}

	var b strings.Builder
	projectName := filepath.Base(filepath.Clean(req.Root))
	fmt.Fprintf(&b, "# Context Bundle — %s\n\n", projectName)
	fmt.Fprintf(&b, "- Files: %d\n", len(files))
	fmt.Fprintf(&b, "- Content size: %d bytes (~%d tokens est., ~4 chars/token)\n", rawTotal, core.EstimateTokens(rawTotal))
	if req.Redact {
		fmt.Fprintf(&b, "- Redaction: enabled (%d finding(s))\n", len(hits))
	} else {
		b.WriteString("- Redaction: disabled\n")
	}

	if req.IncludeTree {
		tree := BuildTreeHeader(paths)
		treeFence := FenceForContent(tree)
		fmt.Fprintf(&b, "\n## File tree\n\n%stext\n%s\n%s\n", treeFence, tree, treeFence)
	}

	b.WriteString("\n## Files\n")
	for _, f := range files {
		writeFileSection(&b, f.path, f.lang, f.content)
	}

	out := b.String()
	totalBytes := int64(len(out))
	return PackOutput{
		Mode:            "bundle",
		Content:         out,
		Files:           paths,
		TotalBytes:      totalBytes,
		TokensEst:       core.EstimateTokens(totalBytes),
		Redacted:        req.Redact,
		Hits:            hits,
		LineComparisons: comparisons,
		Warnings:        warnings,
	}, nil
}

func loadPreparedFiles(root string, requested []string, redact, includePreview bool, maxFileBytes int64) ([]preparedFile, []core.RedactionHit, []LineComparison, []string, error) {
	seen := make(map[string]bool, len(requested))
	sorted := make([]string, 0, len(requested))
	for _, p := range requested {
		clean := strings.TrimSpace(filepath.ToSlash(p))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		sorted = append(sorted, clean)
	}
	slices.Sort(sorted)

	prepared := make([]preparedFile, 0, len(sorted))
	var allHits []core.RedactionHit
	var allComparisons []LineComparison
	var warnings []string

	for _, rel := range sorted {
		text, err := core.ReadFileSafe(root, rel, maxFileBytes)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped %s: %v", rel, err))
			continue
		}
		finalText := text
		if redact {
			redacted, hits := core.RedactText(rel, text)
			if len(hits) > 0 {
				allHits = append(allHits, hits...)
				if includePreview {
					allComparisons = append(allComparisons, compareRedactedLines(text, redacted, hits)...)
				}
			}
			finalText = redacted
		}
		prepared = append(prepared, preparedFile{
			path:     rel,
			lang:     LanguageForPath(rel),
			content:  finalText,
			rawBytes: int64(len(finalText)),
		})
	}
	return prepared, allHits, allComparisons, warnings, nil
}

func writeFileSection(b *strings.Builder, relPath, lang, content string) {
	fence := FenceForContent(content)
	fmt.Fprintf(b, "\n### `%s`\n\n%s%s\n%s", relPath, fence, lang, content)
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "%s\n", fence)
}

func compareRedactedLines(orig, redacted string, hits []core.RedactionHit) []LineComparison {
	origLines := strings.Split(orig, "\n")
	redLines := strings.Split(redacted, "\n")
	seen := make(map[int]bool, len(hits))
	out := make([]LineComparison, 0, len(hits))
	for _, h := range hits {
		if seen[h.Line] {
			continue
		}
		seen[h.Line] = true
		idx := h.Line - 1
		if idx < 0 || idx >= len(origLines) || idx >= len(redLines) {
			continue
		}
		out = append(out, LineComparison{
			File:     h.File,
			Line:     h.Line,
			Rule:     h.Rule,
			Original: truncateLine(strings.TrimRight(origLines[idx], "\r")),
			Redacted: truncateLine(strings.TrimRight(redLines[idx], "\r")),
		})
	}
	return out
}

func truncateLine(s string) string {
	const limit = 200
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit-3]) + "..."
}
