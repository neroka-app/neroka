package agent

import (
	"fmt"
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

// ungrammatical pairs a splice of two answers leaves behind: a gerund
// straight after "going" or "gonna" occurs in no English sentence.
var splicedPair = regexp.MustCompile(`\b(?:going|gonna) (?:making|doing|being|having|coming|getting|taking|saying|thinking|telling|asking|looking|feeling|trying|meaning|going)\b`)

// Broken reports whether a message is garbled and why: a two-character
// pattern repeated more than maxRun times in a row, one symbol or emoji
// making up more than a tenth of a message longer than minShareLength, or a
// word pair that marks spliced answers (a burst answered in one breath).
// A broken message is never sent.
func Broken(text string) (string, bool) {
	runes := []rune(text)
	if cut := twoCharRunAt(runes); cut >= 0 {
		return fmt.Sprintf("a two-character pattern repeats more than %d times from character %d", maxRun, cut), true
	}
	if pair := splicedPair.FindString(strings.ToLower(text)); pair != "" {
		return `the word pair "` + pair + `" marks spliced answers`, true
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
		return fmt.Sprintf("the symbol %q makes up %d%% of the message", r, n*100/len(runes)), true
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
