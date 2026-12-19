package agent_test

import (
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/agent"
)

func TestFormat(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want []string
	}{
		{"plain", "hey you", []string{"hey you"}},
		{"code fence", "here\n```go\nprint(1)\n```\ndone", []string{"here\nprint(1)\ndone"}},
		{"fence around everything", "```\njust text\n```", []string{"just text"}},
		{"inline fence and emphasis", "use `go test` now **please** *really* __now__ ~~maybe~~", []string{"use go test now please really now maybe"}},
		{"heading and list", "# Title\n- one\n- two", []string{"Title\none\ntwo"}},
		{"link", "see [docs](https://x.test/a?b=1) here", []string{"see docs here"}},
		{"split at blank lines", "one\n\ntwo\n\n\nthree", []string{"one", "two", "three"}},
		{"four paragraphs joined into the third", "1\n\n2\n\n3\n\n4", []string{"1", "2", "3\n\n4"}},
		{"leading emphasis kept apart", "snake_case_name stays", []string{"snake_case_name stays"}},
		{"blank", " \n```\n``` ", nil},
		{"windows newlines", "a\r\n\r\nb", []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := agent.Format(tc.in)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("Format = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatRespectsDiscordLimit(t *testing.T) {
	for _, in := range []string{
		strings.Repeat("a", 4500),
		strings.Repeat("word ", 450),
		strings.Repeat("line\n", 700),
		strings.Repeat("x", 1999) + "\n" + strings.Repeat("y", 1999),
	} {
		messages := agent.Format(in)
		if len(messages) == 0 {
			t.Fatal("no messages")
		}
		var joined strings.Builder
		for _, m := range messages {
			joined.WriteString(strings.TrimSpace(m))
		}
		if got := squash(joined.String()); got != squash(in) {
			t.Errorf("content lost: %d vs %d runes", len(got), len(squash(in)))
		}
	}
}

func squash(s string) string {
	return strings.NewReplacer(" ", "", "\n", "").Replace(s)
}

func TestFormatSplitsLongReplyWithinThreeMessagesWhenPossible(t *testing.T) {
	messages := agent.Format("a\n\nb\n\nc\n\nd\n\ne")
	if len(messages) != 3 {
		t.Errorf("got %d messages, want 3: %q", len(messages), messages)
	}
}

func TestBroken(t *testing.T) {
	long := "i hear you, oppa. that sounds like a heavy day and i am here " + strings.Repeat("🖤]", 150) + " i'm not going to invent a memory for us just to make tonight easier"
	if reason, broken := agent.Broken(long); !broken || !strings.Contains(reason, "two-character pattern") {
		t.Errorf("two-character run: %v %q", broken, reason)
	}
	if reason, broken := agent.Broken("sure " + strings.Repeat("a", 60)); !broken || !strings.Contains(reason, "two-character") {
		t.Errorf("one character run: %v %q", broken, reason)
	}
	if reason, broken := agent.Broken("i am here for you tonight and always, oppa, really " + strings.Repeat("♥", 12) + " and there for whatever you need"); !broken || !strings.Contains(reason, "symbol") {
		t.Errorf("symbol share: %v %q", broken, reason)
	}
	for _, fine := range []string{"hey you ♥", "nope, not today oppa", strings.Repeat("word ", 80), "🖤", "still here, oppa 🖤", "i'm not going anywhere, so either talk to me or let me tuck you in"} {
		if reason, broken := agent.Broken(fine); broken {
			t.Errorf("%q is not broken: %q", fine, reason)
		}
	}
}

// The garbled reply of a burst on the server: answers to several messages
// spliced into one line.
func TestBrokenRecognisesTheGarbledBurstReply(t *testing.T) {
	const garbled = "still here, oppa flirt, i'm not going making anywhere"
	reason, broken := agent.Broken(garbled)
	if !broken || !strings.Contains(reason, "going making") {
		t.Errorf("the garbled burst reply is not recognised: %v %q", broken, reason)
	}
}
