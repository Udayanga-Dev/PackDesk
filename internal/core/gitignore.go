package core

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type ignoreRule struct {
	pattern  []string
	base     int
	negated  bool
	anchored bool
	dirOnly  bool
}

type ignoreMatcher struct {
	rules []ignoreRule
}

// loadAncestorIgnoreRules walks from the enclosing .git root (if any) down to root
// and collects .gitignore rules along with the relative depth prefix of root.
func loadAncestorIgnoreRules(root string) (ignoreMatcher, []string, error) {
	gitRoot := root
	for candidate := root; ; candidate = filepath.Dir(candidate) {
		_, err := os.Lstat(filepath.Join(candidate, ".git"))
		if err == nil {
			gitRoot = candidate
			break
		}
		if !os.IsNotExist(err) {
			return ignoreMatcher{}, nil, err
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			break
		}
	}

	rel, err := filepath.Rel(gitRoot, root)
	if err != nil {
		return ignoreMatcher{}, nil, err
	}
	var prefix []string
	if rel != "." {
		prefix = strings.Split(filepath.ToSlash(rel), "/")
	}

	var matcher ignoreMatcher
	current := gitRoot
	for depth := 0; depth < len(prefix); depth++ {
		rules, err := readIgnoreFile(filepath.Join(current, ".gitignore"), depth)
		if err != nil {
			return ignoreMatcher{}, nil, err
		}
		matcher.rules = append(matcher.rules, rules...)
		current = filepath.Join(current, prefix[depth])
	}
	return matcher, prefix, nil
}

func (m ignoreMatcher) withDirRules(dirPath string, base int) (ignoreMatcher, error) {
	rules, err := readIgnoreFile(filepath.Join(dirPath, ".gitignore"), base)
	if err != nil || len(rules) == 0 {
		return m, err
	}
	combined := make([]ignoreRule, len(m.rules)+len(rules))
	copy(combined, m.rules)
	copy(combined[len(m.rules):], rules)
	return ignoreMatcher{rules: combined}, nil
}

func (m ignoreMatcher) isIgnored(parts []string, isDir bool) bool {
	if len(m.rules) == 0 {
		return false
	}
	ignored := false
	for _, rule := range m.rules {
		if rule.dirOnly && !isDir {
			continue
		}
		if rule.base >= len(parts) {
			continue
		}
		relative := parts[rule.base:]
		matched := false
		if rule.anchored {
			matched = matchIgnorePath(rule.pattern, relative)
		} else {
			matched, _ = path.Match(rule.pattern[0], relative[len(relative)-1])
		}
		if matched {
			ignored = !rule.negated
		}
	}
	return ignored
}

func readIgnoreFile(filename string, base int) ([]ignoreRule, error) {
	info, err := os.Lstat(filename)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var rules []ignoreRule
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		pattern := scanner.Text()
		if line == 1 {
			pattern = strings.TrimPrefix(pattern, "\uFEFF")
		}
		pattern = trimPatternSpaces(pattern)
		if pattern == "" || strings.HasPrefix(pattern, "#") {
			continue
		}
		pattern, negated := strings.CutPrefix(pattern, "!")
		pattern, dirOnly := strings.CutSuffix(pattern, "/")
		pattern, rooted := strings.CutPrefix(pattern, "/")
		if pattern == "" {
			continue
		}
		parts := strings.Split(pattern, "/")
		for i, part := range parts {
			parts[i] = translateNegatedClass(part)
		}
		rules = append(rules, ignoreRule{
			pattern:  parts,
			base:     base,
			negated:  negated,
			anchored: rooted || len(parts) > 1,
			dirOnly:  dirOnly,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	return rules, nil
}

func trimPatternSpaces(pattern string) string {
	for len(pattern) > 0 && pattern[len(pattern)-1] == ' ' {
		i := len(pattern) - 2
		for i >= 0 && pattern[i] == '\\' {
			i--
		}
		if (len(pattern)-2-i)%2 == 1 {
			break
		}
		pattern = pattern[:len(pattern)-1]
	}
	return pattern
}

func translateNegatedClass(pattern string) string {
	if !strings.Contains(pattern, "[!") {
		return pattern
	}
	buf := []byte(pattern)
	for i := 0; i+1 < len(buf); i++ {
		switch {
		case buf[i] == '\\':
			i++
		case buf[i] == '[' && buf[i+1] == '!':
			buf[i+1] = '^'
		}
	}
	return string(buf)
}

func matchIgnorePath(pattern, parts []string) bool {
	type pos struct{ p, s int }
	visited := make(map[pos]bool)
	var match func(int, int) bool
	match = func(i, j int) bool {
		if i == len(pattern) {
			return j == len(parts)
		}
		state := pos{i, j}
		if visited[state] {
			return false
		}
		visited[state] = true
		if pattern[i] == "**" {
			if i == len(pattern)-1 {
				return j < len(parts)
			}
			return match(i+1, j) || (j < len(parts) && match(i, j+1))
		}
		if j == len(parts) {
			return false
		}
		ok, _ := path.Match(pattern[i], parts[j])
		return ok && match(i+1, j+1)
	}
	return match(0, 0)
}
