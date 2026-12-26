package memo

import (
	"strings"
	"unicode"
)

// ExtractTags extracts unique #tags from Markdown content while skipping fenced code blocks,
// inline code spans, and URL fragments (e.g., https://example.com#section).
func ExtractTags(content string) []string {
	lines := strings.Split(content, "\n")
	seen := make(map[string]bool)
	var out []string

	inFence := false
	fenceChar := byte(0)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence {
			continue
		}

		// Strip inline code spans (`...`)
		cleaned := stripInlineCode(line)
		runes := []rune(cleaned)
		for i := 0; i < len(runes); i++ {
			if runes[i] != '#' {
				continue
			}
			// Must be at start of line or preceded by whitespace / CJK punctuation (not part of URL or word)
			if i > 0 {
				prev := runes[i-1]
				if !unicode.IsSpace(prev) && prev != '(' && prev != '[' && prev != '（' && prev != '，' && prev != ',' {
					continue
				}
			}
			// Must not be a Markdown heading like "# Heading" (next char cannot be '#' or space)
			if i+1 >= len(runes) {
				continue
			}
			next := runes[i+1]
			if next == '#' || unicode.IsSpace(next) || !isTagStart(next) {
				continue
			}
			j := i + 1
			for j < len(runes) && isTagPart(runes[j]) {
				j++
			}
			tag := strings.TrimRight(string(runes[i+1:j]), "/-_")
			if tag != "" && len([]rune(tag)) <= 64 {
				lower := strings.ToLower(tag)
				if !seen[lower] {
					seen[lower] = true
					out = append(out, tag)
				}
			}
			i = j - 1
		}
	}
	return out
}

func stripInlineCode(line string) string {
	var b strings.Builder
	inCode := false
	for i := 0; i < len(line); i++ {
		if line[i] == '`' {
			inCode = !inCode
			b.WriteByte(' ')
			continue
		}
		if !inCode {
			b.WriteByte(line[i])
		}
	}
	return b.String()
}

func isTagStart(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isTagPart(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '/'
}
