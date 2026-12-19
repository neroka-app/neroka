package agent

import (
	"regexp"
	"strings"
)

// Discord limits and the owner's message rules.
const (
	MaxMessages     = 3    // messages per reply
	MaxMessageChars = 2000 // Discord's hard limit per message
)

var (
	fence   = regexp.MustCompile("(?m)(^|\\n)[ \\t]*```[\\w-]*[ \\t]*(\\n|$)|[ \\t]*```[ \\t]*")
	link    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	heading = regexp.MustCompile(`(?m)^[ \\t]{0,3}#{1,6}[ \t]+`)
	list    = regexp.MustCompile(`(?m)^[ \\t]*(?:[-*+]|\d+[.)])[ \t]+`)
	ticks   = regexp.MustCompile("`+")
	split   = regexp.MustCompile(`\n\s*\n`)
	// emphasis needs a non-word character (or a line edge) on the outside so
	// that snake_case_name and a*b*c survive
	underscore = regexp.MustCompile(`(^|[^\w\\])(_{1,3})([^_\n]+?)_{1,3}`)
	star       = regexp.MustCompile(`(^|[^\w\\])(\*{1,3})([^*\n]+?)\*{1,3}`)
	strike     = regexp.MustCompile(`(^|[^\w])(~{2}|==)([^~\n=]+?)(?:~{2}|==)`)
)

// Format turns model output into plain channel messages: code fences and
// markdown are stripped, the text is split at blank lines into at most
// MaxMessages messages (the rest is joined onto the last), and no message is
// longer than MaxMessageChars runes. Blank input yields no messages.
func Format(text string) []string {
	plain := Strip(text)
	var parts []string
	for _, para := range split.Split(plain, -1) {
		if para = strings.TrimSpace(para); para != "" {
			parts = append(parts, para)
		}
	}
	if len(parts) > MaxMessages {
		parts = append(parts[:MaxMessages-1], strings.Join(parts[MaxMessages-1:], "\n\n"))
	}
	messages := make([]string, 0, len(parts))
	for _, p := range parts {
		messages = append(messages, chunk(p)...)
	}
	return messages
}

// Strip removes code fences, markdown emphasis, links, headings and list
// markers.
func Strip(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = fence.ReplaceAllString(text, "$1")
	text = link.ReplaceAllString(text, "$1")
	text = heading.ReplaceAllString(text, "")
	text = list.ReplaceAllString(text, "")
	for range 3 {
		next := stripMarks(text, underscore)
		next = stripMarks(next, star)
		next = stripMarks(next, strike)
		if next == text {
			break
		}
		text = next
	}
	text = ticks.ReplaceAllString(text, "")
	return strings.TrimSpace(text)
}

// chunk splits s into pieces of at most MaxMessageChars runes, preferring a
// line or space boundary in the second half of the limit.
func chunk(s string) []string {
	var out []string
	for {
		runes := []rune(s)
		if len(runes) <= MaxMessageChars {
			if s != "" {
				out = append(out, s)
			}
			return out
		}
		window := string(runes[:MaxMessageChars])
		cut := strings.LastIndexAny(window, "\n ")
		if cut <= MaxMessageChars/2 {
			cut = len(window)
		}
		out = append(out, strings.TrimRight(window[:cut], " \n"))
		s = strings.TrimLeft(s[cut:], " \n")
	}
}

// stripMarks removes the delimiter runs of every emphasis match whose closing
// run is followed by a non-word character or the end of the text.
func stripMarks(text string, re *regexp.Regexp) string {
	var out strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		end := m[1]
		if end < len(text) && isWord(text[end]) {
			continue
		}
		out.WriteString(text[last:m[0]])
		out.WriteString(text[m[2]:m[3]])
		out.WriteString(text[m[6]:m[7]])
		last = end
	}
	out.WriteString(text[last:])
	return out.String()
}

func isWord(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}
