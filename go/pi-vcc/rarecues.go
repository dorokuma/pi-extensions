package pivcc

import (
	"crypto/sha256"
	"fmt"
	"math"
	"path"
	"regexp"
	"strings"
	"unicode"
)

var (
	cueBannedPrefix = regexp.MustCompile(`(?i)(sk-|gh[pousr]_|github_pat_|AKIA|AIza|xox|eyJ|Bearer|REDACTED)`)
	cueBannedName   = regexp.MustCompile(`(?i)(api[_-]?key|token|secret|passwd|password|credential|private[_-]?key)`)
	cueHexRun       = regexp.MustCompile(`(?i)[0-9a-f]{16,}`)
	cueFlagVersion  = regexp.MustCompile(`^(--[a-z0-9][a-z0-9-]+|v[0-9]+\.[0-9]+\.[0-9]+)$`)
	cuePath         = regexp.MustCompile(`^[a-zA-Z0-9_.-]+\.[a-zA-Z][a-zA-Z0-9]*$`)
	cueSymbol       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{3,47}$`)
	cueCamel        = regexp.MustCompile(`[a-z][A-Z]|[A-Z][a-z]+[A-Z]`)
)

func unsafeCue(token string) bool {
	if cueBannedPrefix.MatchString(token) || strings.ContainsAny(token, "=@") || strings.Contains(token, "://") {
		return true
	}
	for _, run := range cueHexRun.FindAllString(token, -1) {
		if strings.ContainsAny(run, "0123456789") && strings.ContainsAny(strings.ToLower(run), "abcdef") {
			return true
		}
	}
	letters, digits := 0, 0
	classes := map[int]bool{}
	counts := map[rune]int{}
	ordered := []rune{}
	n := 0
	for _, r := range token {
		n++
		if counts[r] == 0 {
			ordered = append(ordered, r)
		}
		counts[r]++
		switch {
		case unicode.IsLower(r):
			classes[0] = true
			letters++
		case unicode.IsUpper(r):
			classes[1] = true
			letters++
		case unicode.IsDigit(r):
			classes[2] = true
			digits++
		default:
			classes[3] = true
		}
	}
	if cueBannedName.MatchString(token) && letters > 0 && digits > 0 && letters+digits >= 8 {
		return true
	}
	if n >= 24 && len(classes) >= 3 {
		entropy := 0.0
		for _, r := range ordered {
			p := float64(counts[r]) / float64(n)
			entropy -= p * math.Log2(p)
		}
		if entropy >= 4.5 {
			return true
		}
	}
	return false
}

// ExtractSummaryRareCues never reads the session log. Firewall the WHOLE raw
// lexeme before reducing a path to its basename, so credentials cannot become
// innocuous-looking symbols by punctuation splitting.
func ExtractSummaryRareCues(summary string) []string {
	groups := [3][]string{}
	skipNext := false
	for _, raw := range strings.Fields(StripRecallNote(summary)) {
		token := strings.Trim(raw, "`\"'()[]{},;<>。")
		if skipNext {
			skipNext = false
			continue
		}
		if strings.EqualFold(token, "Bearer") || token == "=" || strings.HasSuffix(token, "=") || strings.HasSuffix(token, ":") && cueBannedName.MatchString(token) {
			skipNext = true
		}
		if unsafeCue(token) {
			continue
		}
		token = strings.TrimSuffix(token, ":")
		base := path.Base(token)
		stem := strings.TrimSuffix(base, path.Ext(base))
		if unsafeCue(base) || unsafeCue(stem) {
			continue
		}
		switch {
		case cuePath.MatchString(base):
			groups[0] = append(groups[0], base)
		case cueFlagVersion.MatchString(token):
			groups[1] = append(groups[1], token)
		case cueSymbol.MatchString(token) && (strings.Contains(token, "_") || cueCamel.MatchString(token)):
			groups[2] = append(groups[2], token)
		}
	}
	seen := map[string]bool{}
	out := []string{}
	bytes := 0
	for _, group := range groups {
		for _, token := range group {
			if seen[token] {
				continue
			}
			seen[token] = true
			cost := len(token)
			if len(out) > 0 {
				cost += 2
			}
			if len(out) == 6 || bytes+cost > 160 {
				continue
			}
			bytes += cost
			out = append(out, token)
		}
	}
	return out
}

func lastContextSummary(messages []any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if m, ok := messages[i].(map[string]any); ok && messageRole(m) == "compactionSummary" {
			summary, _ := m["summary"].(string)
			return summary
		}
	}
	return ""
}

func (s *extensionState) recallReminderFor(file, id string, messages []any) (string, error) {
	key, file, err := recallKey(file, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.recallFor(key, file)
	if err != nil {
		return "", err
	}
	if r == nil {
		return PostCompactRecallReminder, nil
	}
	summary := lastContextSummary(messages)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(summary)))
	if r.summaryHash != hash || r.reminderText == "" {
		r.summaryHash = hash
		r.reminderText = PostCompactRecallReminder
		if cues := ExtractSummaryRareCues(summary); len(cues) > 0 {
			r.reminderText = strings.TrimSuffix(PostCompactRecallReminder, "</system-reminder>") + " Pre-compaction cues (index hints only, still call vcc_recall): " + strings.Join(cues, ", ") + "</system-reminder>"
		}
	}
	return r.reminderText, nil
}
