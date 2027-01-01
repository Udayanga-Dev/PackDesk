package core

import (
	"regexp"
	"strings"
)

const (
	PlaceholderSecret = "[REDACTED_SECRET]"
	PlaceholderKey    = "[REDACTED_KEY]"
	PlaceholderToken  = "[REDACTED_TOKEN]"

	maxPreviewLen = 140
)

// RedactionHit describes a single redacted match without storing the raw secret value.
type RedactionHit struct {
	File        string `json:"file"`
	Line        int    `json:"line"`
	Rule        string `json:"rule"`
	Placeholder string `json:"placeholder"`
	Preview     string `json:"preview"`
}

type tokenRule struct {
	label       string
	placeholder string
	re          *regexp.Regexp
	valueGroup  int
}

var (
	privateKeyBeginRe = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)
	privateKeyEndRe   = regexp.MustCompile(`-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----`)

	// Ordered from most specific to more general so placeholders stay informative.
	// Patterns reuse and tighten EnvDesk's verified secret rules.
	inlineSecretRules = []tokenRule{
		{
			label:       "sk- API token",
			placeholder: PlaceholderKey,
			re:          regexp.MustCompile(`\bsk[-_](?:proj[-_]|ant[-_]|live[-_]|test[-_])?[A-Za-z0-9_-]{16,}`),
		},
		{
			label:       "GitHub token",
			placeholder: PlaceholderToken,
			re:          regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_)[A-Za-z0-9_]{12,}`),
		},
		{
			label:       "AWS access key",
			placeholder: PlaceholderKey,
			re:          regexp.MustCompile(`\bAKIA[A-Z0-9]{12,}\b`),
		},
		{
			label:       "Google API key",
			placeholder: PlaceholderKey,
			re:          regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}\b`),
		},
		{
			label:       "Slack token",
			placeholder: PlaceholderToken,
			re:          regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{12,}`),
		},
		{
			label:       "connection string",
			placeholder: PlaceholderSecret,
			re:          regexp.MustCompile(`(?i)\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis(?:s)?|amqp(?:s)?)://[^\s:'"` + "`" + `]+:([^\s@'"` + "`" + `]+)@[^\s'"` + "`" + `]+`),
			valueGroup:  1,
		},
		{
			label:       "bearer token",
			placeholder: PlaceholderToken,
			re:          regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9_.~+/=-]{12,})`),
			valueGroup:  1,
		},
	}

	// Matches common env / config assignments such as:
	//   DB_PASSWORD=supersecret
	//   api_key: "abc123def456"
	//   "client_secret": "xyz"
	secretAssignRe = regexp.MustCompile(`(?i)^([ \t+\-]*["']?(?:[A-Z0-9_.-]*[_.-])?(?:password|passwd|secret|token|private[_.-]?key|api[_.-]?key|access[_.-]?key|auth[_.-]?token|client[_.-]?secret|signing[_.-]?key|webhook[_.-]?secret)["']?[ \t]*[:=][ \t]*)(.*)$`)

	secretKeyHintRe = regexp.MustCompile(`(?i)key`)
	placeholderRe   = regexp.MustCompile(`(?i)^(?:\[REDACTED_[A-Z]+\]|<[^>]+>|\$\{[^}]+\}|\$[A-Z_][A-Z0-9_]*|changeme|change-me|replace-me|your_password_here|your[-_][a-z_]+|example|placeholder|redacted|none|null|true|false|nil|undefined|todo|xxx+|\*+)$`)
	codeRefRe       = regexp.MustCompile(`^(?:os\.Getenv|os\.LookupEnv|process\.env|env\.|config\.|settings\.|getenv\()`)
	uuidRe          = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	diffHeaderRe    = regexp.MustCompile(`^(?:diff --git |index [0-9a-f]+\.\.[0-9a-f]+|--- |\+\+\+ |@@ )`)
)

// RedactText scans text for known secret formats and returns redacted output
// alongside metadata for every finding. Raw secret values are never stored in hits.
func RedactText(file, content string) (string, []RedactionHit) {
	if content == "" {
		return "", nil
	}
	lines := strings.Split(content, "\n")
	var hits []RedactionHit
	inPrivateKey := false

	for i, rawLine := range lines {
		hasCR := strings.HasSuffix(rawLine, "\r")
		line := rawLine
		if hasCR {
			line = rawLine[:len(rawLine)-1]
		}
		lineNum := i + 1

		if inPrivateKey {
			if privateKeyEndRe.MatchString(line) {
				inPrivateKey = false
			}
			redacted := PlaceholderKey
			if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
				redacted = line[:1] + PlaceholderKey
			}
			if hasCR {
				lines[i] = redacted + "\r"
			} else {
				lines[i] = redacted
			}
			continue
		}

		if privateKeyBeginRe.MatchString(line) {
			prefix := ""
			if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
				prefix = line[:1]
			}
			if !privateKeyEndRe.MatchString(line) {
				inPrivateKey = true
			}
			redacted := prefix + PlaceholderKey
			if hasCR {
				lines[i] = redacted + "\r"
			} else {
				lines[i] = redacted
			}
			hits = append(hits, RedactionHit{
				File:        file,
				Line:        lineNum,
				Rule:        "private key block",
				Placeholder: PlaceholderKey,
				Preview:     truncatePreview(redacted),
			})
			continue
		}

		if diffHeaderRe.MatchString(line) {
			continue
		}

		updated, lineRules := redactLine(line)
		if len(lineRules) > 0 {
			if hasCR {
				lines[i] = updated + "\r"
			} else {
				lines[i] = updated
			}
			preview := truncatePreview(strings.TrimSpace(updated))
			for _, matched := range lineRules {
				hits = append(hits, RedactionHit{
					File:        file,
					Line:        lineNum,
					Rule:        matched.rule,
					Placeholder: matched.placeholder,
					Preview:     preview,
				})
			}
		}
	}

	if len(hits) == 0 {
		return content, nil
	}
	return strings.Join(lines, "\n"), hits
}

type lineMatch struct {
	rule        string
	placeholder string
}

func redactLine(line string) (string, []lineMatch) {
	updated := line
	var matches []lineMatch

	for _, rule := range inlineSecretRules {
		locs := rule.re.FindAllStringSubmatchIndex(updated, -1)
		if len(locs) == 0 {
			continue
		}
		var b strings.Builder
		last := 0
		replaced := false
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if rule.valueGroup > 0 {
				g := rule.valueGroup * 2
				if loc[g] < 0 || loc[g+1] < 0 {
					continue
				}
				start, end = loc[g], loc[g+1]
			}
			val := updated[start:end]
			if isSafePlaceholder(val) {
				continue
			}
			b.WriteString(updated[last:start])
			b.WriteString(rule.placeholder)
			last = end
			replaced = true
			matches = append(matches, lineMatch{rule: rule.label, placeholder: rule.placeholder})
		}
		if replaced {
			b.WriteString(updated[last:])
			updated = b.String()
		}
	}

	if next, ph, ok := redactSecretAssignment(updated); ok {
		updated = next
		matches = append(matches, lineMatch{rule: "secret assignment", placeholder: ph})
	}

	return updated, matches
}

func redactSecretAssignment(line string) (string, string, bool) {
	m := secretAssignRe.FindStringSubmatchIndex(line)
	if m == nil {
		return line, "", false
	}
	prefix := line[m[2]:m[3]]
	rhs := line[m[4]:m[5]]
	trimmed := strings.TrimSpace(rhs)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
		return line, "", false
	}

	// Preserve trailing comma/semicolon/inline comment where clear.
	suffix := ""
	coreVal := trimmed
	if strings.HasSuffix(coreVal, ",") || strings.HasSuffix(coreVal, ";") {
		suffix = coreVal[len(coreVal)-1:]
		coreVal = strings.TrimSpace(coreVal[:len(coreVal)-1])
	}

	quote := ""
	unquoted := coreVal
	if len(coreVal) >= 2 && (coreVal[0] == '"' || coreVal[0] == '\'' || coreVal[0] == '`') && coreVal[len(coreVal)-1] == coreVal[0] {
		quote = coreVal[:1]
		unquoted = coreVal[1 : len(coreVal)-1]
	} else {
		// Unquoted RHS may carry an inline comment.
		if idx := strings.Index(coreVal, " #"); idx > 0 {
			suffix = coreVal[idx:] + suffix
			unquoted = strings.TrimSpace(coreVal[:idx])
		} else if idx := strings.Index(coreVal, " //"); idx > 0 {
			suffix = coreVal[idx:] + suffix
			unquoted = strings.TrimSpace(coreVal[:idx])
		}
		// Skip code expressions, type declarations, empty literals, and placeholders.
		if strings.ContainsAny(unquoted, "(){}") && !strings.HasPrefix(unquoted, "$") {
			return line, "", false
		}
		if strings.Contains(prefix, ":") && strings.HasPrefix(unquoted, "string") {
			return line, "", false
		}
	}

	if len(unquoted) < 6 {
		return line, "", false
	}
	if isSafePlaceholder(unquoted) || codeRefRe.MatchString(unquoted) || uuidRe.MatchString(unquoted) {
		return line, "", false
	}
	if strings.Contains(unquoted, PlaceholderSecret) || strings.Contains(unquoted, PlaceholderKey) || strings.Contains(unquoted, PlaceholderToken) {
		return line, "", false
	}

	placeholder := PlaceholderSecret
	if secretKeyHintRe.MatchString(prefix) {
		placeholder = PlaceholderKey
	}
	return prefix + quote + placeholder + quote + suffix, placeholder, true
}

func isSafePlaceholder(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return true
	}
	if placeholderRe.MatchString(v) {
		return true
	}
	lower := strings.ToLower(v)
	return lower == "user" || lower == "pass" || lower == "password"
}

func truncatePreview(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxPreviewLen {
		return s
	}
	return string(runes[:maxPreviewLen-3]) + "..."
}
