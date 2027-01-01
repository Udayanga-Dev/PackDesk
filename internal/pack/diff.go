package pack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"packdesk/internal/core"
)

const gitTimeout = 10 * time.Second

// GitInfo describes the local git repository state for a scanned folder.
type GitInfo struct {
	IsGit    bool     `json:"isGit"`
	Branch   string   `json:"branch"`
	BaseRefs []string `json:"baseRefs"`
	Message  string   `json:"message,omitempty"`
}

// DiffRequest configures a git diff review export.
type DiffRequest struct {
	Root           string `json:"root"`
	Scope          string `json:"scope"` // "staged", "unstaged", or "base"
	BaseRef        string `json:"baseRef"`
	IncludeContext bool   `json:"includeContext"`
	Redact         bool   `json:"redact"`
	IncludePreview bool   `json:"includePreview"`
	MaxFileBytes   int64  `json:"maxFileBytes"`
}

// DetectGitRepo checks whether root is inside a git repository and lists available refs.
// Non-git folders return IsGit=false with a nil error.
func DetectGitRepo(ctx context.Context, root string) GitInfo {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return GitInfo{IsGit: false, Message: "invalid directory path"}
	}
	top, err := runGit(ctx, absRoot, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(top) != "true" {
		return GitInfo{IsGit: false, Message: "Not a git repository."}
	}

	info := GitInfo{IsGit: true, BaseRefs: []string{}}
	if branch, err := runGit(ctx, absRoot, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		info.Branch = strings.TrimSpace(branch)
	}

	seen := map[string]bool{}
	addRef := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] || strings.HasPrefix(ref, "-") || strings.HasSuffix(ref, "/HEAD") {
			return
		}
		seen[ref] = true
		info.BaseRefs = append(info.BaseRefs, ref)
	}

	if out, err := runGit(ctx, absRoot, "for-each-ref", "--format=%(refname:short)", "refs/heads", "refs/remotes"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			addRef(line)
		}
	}
	if out, err := runGit(ctx, absRoot, "tag", "--sort=-creatordate"); err == nil {
		count := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			addRef(line)
			count++
			if count >= 10 {
				break
			}
		}
	}
	addRef("HEAD")
	if _, err := runGit(ctx, absRoot, "rev-parse", "--verify", "--quiet", "HEAD~1^{commit}"); err == nil {
		addRef("HEAD~1")
	}

	return info
}

// BuildDiffPack generates a Markdown diff review document from local git state.
func BuildDiffPack(ctx context.Context, req DiffRequest) (PackOutput, error) {
	info := DetectGitRepo(ctx, req.Root)
	if !info.IsGit {
		return PackOutput{
			Mode:      "diff",
			DiffScope: req.Scope,
			Redacted:  req.Redact,
			Warnings:  []string{"Selected folder is not a git repository."},
		}, nil
	}

	absRoot, err := filepath.Abs(req.Root)
	if err != nil {
		return PackOutput{}, err
	}

	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "unstaged"
	}

	var diffArgs []string
	var nameArgs []string
	baseRef := strings.TrimSpace(req.BaseRef)

	switch scope {
	case "staged":
		diffArgs = []string{"diff", "--cached", "--no-ext-diff", "--no-color", "--"}
		nameArgs = []string{"diff", "--cached", "--name-only", "--"}
	case "unstaged":
		diffArgs = []string{"diff", "--no-ext-diff", "--no-color", "--"}
		nameArgs = []string{"diff", "--name-only", "--"}
	case "base":
		if err := validateGitRef(baseRef); err != nil {
			return PackOutput{}, err
		}
		if _, err := runGit(ctx, absRoot, "rev-parse", "--verify", "--quiet", "--end-of-options", baseRef+"^{commit}"); err != nil {
			return PackOutput{}, fmt.Errorf("unknown base ref %q", baseRef)
		}
		diffArgs = []string{"diff", "--no-ext-diff", "--no-color", baseRef, "--"}
		nameArgs = []string{"diff", "--name-only", baseRef, "--"}
	default:
		return PackOutput{}, fmt.Errorf("unsupported diff scope %q", req.Scope)
	}

	rawDiff, err := runGit(ctx, absRoot, diffArgs...)
	if err != nil {
		return PackOutput{}, fmt.Errorf("git diff failed: %w", err)
	}
	rawNames, err := runGit(ctx, absRoot, nameArgs...)
	if err != nil {
		return PackOutput{}, fmt.Errorf("git diff --name-only failed: %w", err)
	}

	touched := parseNameList(rawNames)
	diffText := rawDiff
	var allHits []core.RedactionHit
	var allComparisons []LineComparison
	var warnings []string

	if req.Redact && diffText != "" {
		redDiff, hits := core.RedactText("(git diff)", diffText)
		if len(hits) > 0 {
			allHits = append(allHits, hits...)
			if req.IncludePreview {
				allComparisons = append(allComparisons, compareRedactedLines(diffText, redDiff, hits)...)
			}
		}
		diffText = redDiff
	}

	var contextFiles []preparedFile
	if req.IncludeContext && len(touched) > 0 {
		pf, cHits, cComps, cWarns, loadErr := loadPreparedFiles(absRoot, touched, req.Redact, req.IncludePreview, req.MaxFileBytes)
		if loadErr != nil {
			return PackOutput{}, loadErr
		}
		contextFiles = pf
		allHits = append(allHits, cHits...)
		allComparisons = append(allComparisons, cComps...)
		warnings = append(warnings, cWarns...)
	}

	var b strings.Builder
	projectName := filepath.Base(filepath.Clean(absRoot))
	fmt.Fprintf(&b, "# Diff Review — %s\n\n", projectName)
	fmt.Fprintf(&b, "- Scope: %s\n", scope)
	if scope == "base" {
		fmt.Fprintf(&b, "- Base ref: %s\n", baseRef)
	}
	if info.Branch != "" {
		fmt.Fprintf(&b, "- Branch: %s\n", info.Branch)
	}
	fmt.Fprintf(&b, "- Touched files: %d\n", len(touched))
	if req.Redact {
		fmt.Fprintf(&b, "- Redaction: enabled (%d finding(s))\n", len(allHits))
	} else {
		b.WriteString("- Redaction: disabled\n")
	}

	if len(touched) > 0 {
		b.WriteString("\n## Touched files\n\n")
		for _, p := range touched {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
	}

	b.WriteString("\n## Patch\n\n")
	if strings.TrimSpace(diffText) == "" {
		b.WriteString("_No differences for the selected scope._\n")
	} else {
		fence := FenceForContent(diffText)
		fmt.Fprintf(&b, "%sdiff\n%s", fence, diffText)
		if !strings.HasSuffix(diffText, "\n") {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s\n", fence)
	}

	if req.IncludeContext && len(contextFiles) > 0 {
		b.WriteString("\n## File context\n")
		for _, f := range contextFiles {
			writeFileSection(&b, f.path, f.lang, f.content)
		}
	}

	out := b.String()
	totalBytes := int64(len(out))
	return PackOutput{
		Mode:            "diff",
		Content:         out,
		Files:           touched,
		TotalBytes:      totalBytes,
		TokensEst:       core.EstimateTokens(totalBytes),
		Redacted:        req.Redact,
		Hits:            allHits,
		LineComparisons: allComparisons,
		Warnings:        warnings,
		DiffScope:       scope,
		BaseRef:         baseRef,
	}, nil
}

func validateGitRef(ref string) error {
	if ref == "" {
		return errors.New("base ref is required")
	}
	if strings.HasPrefix(ref, "-") {
		return errors.New("base ref cannot start with '-'")
	}
	if len(ref) > 256 {
		return errors.New("base ref is too long")
	}
	for _, r := range ref {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("base ref contains invalid characters")
		}
	}
	return nil
}

func parseNameList(raw string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		p := strings.TrimSpace(line)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return "", errors.New("git command timed out")
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return "", err
		}
		return "", fmt.Errorf("%s", msg)
	}
	return stdout.String(), nil
}
