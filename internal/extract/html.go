package extract

import (
	"html"
	"regexp"
	"strings"
)

var (
	reBlockTag = regexp.MustCompile(`(?i)<\s*(br|/p|/li|/div|/h\d|/tr)\s*/?>`)
	reLiOpen   = regexp.MustCompile(`(?i)<\s*li[^>]*>`)
	reTag      = regexp.MustCompile(`<[^>]*>`)
	reSpaces   = regexp.MustCompile(`[ \t\x{00a0}]+`)
	reNewlines = regexp.MustCompile(`\n\s*\n+`)
)

// StripHTML converts an HTML fragment into readable plain text, keeping
// line breaks for block elements and list items.
func StripHTML(s string) string {
	s = reBlockTag.ReplaceAllString(s, "\n")
	s = reLiOpen.ReplaceAllString(s, "• ")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reSpaces.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = strings.Join(lines, "\n")
	return strings.TrimSpace(reNewlines.ReplaceAllString(s, "\n\n"))
}
