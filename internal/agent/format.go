package agent

import (
	"regexp"
	"strings"
	"unicode"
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

const (
	// maxRun is the number of consecutive repetitions of a two-character
	// pattern that marks a message as broken.
	maxRun = 8
	// minShareLength is the length from which one character making up a
	// tenth of the message counts; short answers are left alone.
	minShareLength = 40
)

// Broken reports whether a message is a decoding breakdown and returns the
// text before the run, for the case where a second attempt breaks too: a
// two-character pattern repeated more than maxRun times in a row, or, in a
// message longer than minShareLength, one symbol or emoji making up more
// than a tenth of it.
func Broken(text string) (string, bool) {
	runes := []rune(text)
	if cut := twoCharRunAt(runes); cut >= 0 {
		return strings.TrimRight(string(runes[:cut]), " \n"), true
	}
	if len(runes) <= minShareLength {
		return "", false
	}
	counts := make(map[rune]int, 16)
	for _, r := range runes {
		counts[r]++
	}
	for r, n := range counts {
		// letters and digits are words; a symbol or emoji making up a tenth
		// of a long message is a breakdown
		if n*10 <= len(runes) || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			continue
		}
		for i := range runes {
			if i+4 <= len(runes) && runes[i] == r && runes[i+1] == r && runes[i+2] == r && runes[i+3] == r {
				return strings.TrimRight(string(runes[:i]), " \n"), true
			}
		}
		return strings.TrimSpace(text), true
	}
	return "", false
}

// twoCharRunAt returns the index where a two-character pattern starts to
// repeat more than maxRun times, or -1.
func twoCharRunAt(runes []rune) int {
	for i := 0; i+2*maxRun+2 <= len(runes); i++ {
		j := i
		for j+3 < len(runes) && runes[j+2] == runes[i] && runes[j+3] == runes[i+1] {
			j += 2
		}
		if (j-i)/2 >= maxRun {
			return i
		}
		if j > i {
			i = j
		}
	}
	return -1
}
