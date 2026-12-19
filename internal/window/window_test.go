package window_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/window"
)

const (
	selfID = snowflake.ID(1)
	annID  = snowflake.ID(2)
	benID  = snowflake.ID(3)
	botID  = snowflake.ID(4)
)

func msg(id snowflake.ID, author snowflake.ID, name, text string) window.Message {
	return window.Message{ID: id, AuthorID: author, Author: name, Content: text, Self: author == selfID}
}

// history is a conversation of n messages alternating Ann, Neroka, Ben.
func history(n int) []window.Message {
	msgs := make([]window.Message, 0, n)
	for i := range n {
		id := snowflake.ID(100 + i)
		switch i % 3 {
		case 0:
			msgs = append(msgs, msg(id, annID, "ann", "a"+string(rune('0'+i%10))))
		case 1:
			msgs = append(msgs, msg(id, selfID, "neroka", "n"+string(rune('0'+i%10))))
		default:
			msgs = append(msgs, msg(id, benID, "ben", "b"+string(rune('0'+i%10))))
		}
	}
	return msgs
}

func renderText(w window.Window) string {
	var b strings.Builder
	for _, t := range w.Turns {
		if t.Self {
			b.WriteString("[neroka] ")
		}
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(t.Text, "\n", " / "), "\n", " / "))
		b.WriteString(" | ")
	}
	return b.String()
}

func TestBuildMergesTurnsAndLeavesOtherBotsOut(t *testing.T) {
	msgs := []window.Message{
		msg(10, annID, "ann", "hey"),
		msg(11, annID, "ann", "you there"),
		{ID: 12, AuthorID: botID, Author: "otherbot", Content: "spam", OtherBot: true},
		msg(13, selfID, "neroka", "hi ann"),
		msg(14, selfID, "neroka", "♥"),
		{ID: 15, AuthorID: benID, Author: "ben", Content: "", Attachments: []string{"[attachment: cat.png]"}},
	}
	w := window.New(window.Config{Messages: 40, MaxChars: 6000}).Build(9, msgs)
	want := "ann wrote: / hey / you there | [neroka] hi ann /  / ♥ | ben wrote: / [attachment: cat.png] | "
	if got := renderText(w); got != want {
		t.Errorf("turns:\n got %q\nwant %q", got, want)
	}
	if w.Messages != 5 || w.Oldest != 10 {
		t.Errorf("messages %d oldest %d", w.Messages, w.Oldest)
	}
	prompt := w.Prompt()
	if len(prompt) != 3 || prompt[0].Role != fantasy.MessageRoleUser || prompt[1].Role != fantasy.MessageRoleAssistant {
		t.Errorf("roles: %+v", prompt)
	}
}

func TestBuildFirstWindowIsNewestNAndSetsAnchor(t *testing.T) {
	b := window.New(window.Config{Messages: 10, MaxChars: 6000})
	w := b.Build(1, history(25))
	if w.Messages != 10 || w.Oldest != 115 {
		t.Errorf("first window: %d messages from %d, want 10 from 115", w.Messages, w.Oldest)
	}
}

// The anchor rule: the window starts at a fixed message and grows until it
// is past twice N, then jumps so that N remain.
func TestAnchorRule(t *testing.T) {
	b := window.New(window.Config{Messages: 5, MaxChars: 6000})
	ch := snowflake.ID(7)
	w := b.Build(ch, history(5)) // 100..104
	if w.Oldest != 100 {
		t.Fatalf("anchor %d, want 100", w.Oldest)
	}
	for extra := 1; extra <= 5; extra++ { // grows past N, anchor holds until 2N
		w = b.Build(ch, history(5+extra))
		if w.Oldest != 100 || w.Messages != 5+extra {
			t.Fatalf("with %d messages: oldest %d, %d messages; want anchor 100 held", 5+extra, w.Oldest, w.Messages)
		}
	}
	w = b.Build(ch, history(11)) // past 2N: jump so N remain
	if w.Oldest != 106 || w.Messages != 5 {
		t.Errorf("after the jump: oldest %d, %d messages; want 106 and 5", w.Oldest, w.Messages)
	}
	if w = b.Build(ch, history(12)); w.Oldest != 106 || w.Messages != 6 {
		t.Errorf("after the jump it holds again: oldest %d, %d messages", w.Oldest, w.Messages)
	}
}

// Two consecutive turns in one channel: the rendered conversation before
// the new message is byte-identical as long as the anchor did not move.
func TestPrefixIsStableBetweenTurns(t *testing.T) {
	b := window.New(window.Config{Messages: 40, MaxChars: 6000})
	ch := snowflake.ID(8)
	msgs := history(21)
	first := b.Build(ch, msgs)
	msgs = append(msgs, msg(500, selfID, "neroka", "reply one"), msg(501, annID, "ann", "second message"))
	second := b.Build(ch, msgs)
	a, z := first.Prompt(), second.Prompt()
	if len(z) != len(a)+2 {
		t.Fatalf("second window has %d turns, want %d", len(z), len(a)+2)
	}
	for i := range a {
		x, _ := fantasy.AsContentType[fantasy.TextPart](a[i].Content[0])
		y, _ := fantasy.AsContentType[fantasy.TextPart](z[i].Content[0])
		if a[i].Role != z[i].Role || x.Text != y.Text {
			t.Fatalf("turn %d differs between the two builds", i)
		}
	}
}

func TestBuildDropsOldestTurnsOverTheCharacterCap(t *testing.T) {
	b := window.New(window.Config{Messages: 40, MaxChars: 60})
	long := strings.Repeat("x", 50)
	w := b.Build(1, []window.Message{msg(1, annID, "ann", long), msg(2, benID, "ben", long), msg(3, selfID, "neroka", "ok")})
	if w.Chars > 60 || len(w.Turns) != 1 || w.Turns[0].Text != "ok" || w.Oldest != 3 {
		t.Errorf("cap: %d chars, %d turns, oldest %d", w.Chars, len(w.Turns), w.Oldest)
	}
	if w = window.New(window.Config{Messages: 0, MaxChars: 60}).Build(1, history(3)); w.Messages != 0 || len(w.Turns) != 0 {
		t.Errorf("window off: %+v", w)
	}
}

// fakeStore serves a channel's messages and records what was asked.
type fakeStore struct {
	msgs    []window.Message
	queries []string
	fail    bool
	err     error // the failure to return when fail is set; errStore when nil
}

func (f *fakeStore) Latest(_ context.Context, _ snowflake.ID, limit int) ([]window.Message, error) {
	f.queries = append(f.queries, "latest")
	if f.fail {
		return nil, storeErrorOf(f)
	}
	if len(f.msgs) > limit {
		return f.msgs[len(f.msgs)-limit:], nil
	}
	return f.msgs, nil
}

func (f *fakeStore) Before(_ context.Context, _ snowflake.ID, before snowflake.ID, limit int) ([]window.Message, error) {
	f.queries = append(f.queries, "before")
	if f.fail {
		return nil, storeErrorOf(f)
	}
	var out []window.Message
	for _, m := range f.msgs {
		if m.ID < before {
			out = append(out, m)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

var errStore = &storeError{}

type storeError struct{}

func (*storeError) Error() string { return "store down" }

func call(t *testing.T, tool fantasy.AgentTool, in window.ReadInput) string {
	t.Helper()
	args, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "c", Name: window.ToolName, Input: string(args)})
	if err != nil {
		t.Fatalf("tool: %v", err)
	}
	return res.Content
}

func TestToolReadsEarlierMessagesOfTheChannelOnly(t *testing.T) {
	store := &fakeStore{msgs: history(10)}
	state := &window.ToolState{}
	tool := window.NewTool(store, 42, state, slog.New(slog.DiscardHandler))
	out := call(t, tool, window.ReadInput{Before: "105", Limit: 3})
	if !strings.Contains(out, "ann wrote") || state.Calls != 1 {
		t.Errorf("tool output %q calls %d", out, state.Calls)
	}
	if len(store.queries) != 1 || store.queries[0] != "before" {
		t.Errorf("queries: %v", store.queries)
	}
}

func TestToolLimits(t *testing.T) {
	store := &fakeStore{msgs: history(100)}
	state := &window.ToolState{}
	tool := window.NewTool(store, 42, state, slog.New(slog.DiscardHandler))
	if bad := call(t, tool, window.ReadInput{Before: "not-an-id"}); !strings.Contains(bad, "must be the id") {
		t.Errorf("bad id: %q", bad)
	}
	call(t, tool, window.ReadInput{Before: "150"})
	call(t, tool, window.ReadInput{Before: "150"})
	third := call(t, tool, window.ReadInput{Before: "150"})
	if state.Calls != window.ToolMaxCalls || !strings.Contains(third, "all you can look up") {
		t.Errorf("calls %d, third answer %q", state.Calls, third)
	}
	if call(t, window.NewTool(&fakeStore{msgs: history(3)}, 1, &window.ToolState{}, slog.New(slog.DiscardHandler)), window.ReadInput{Before: "100"}) != "nothing earlier than that" {
		t.Error("want nothing earlier")
	}
	// the character cap of a turn ends the output
	long := make([]window.Message, 0, 60)
	for i := range 60 {
		long = append(long, msg(snowflake.ID(1000+i), annID, "ann", strings.Repeat("y", 400)))
	}
	st := &window.ToolState{}
	out := call(t, window.NewTool(&fakeStore{msgs: long}, 1, st, slog.New(slog.DiscardHandler)), window.ReadInput{Before: "99999", Limit: 50})
	if st.Chars > window.ToolMaxResultChars || len(out) > window.ToolMaxResultChars {
		t.Errorf("chars %d, output %d", st.Chars, len(out))
	}
	res, runErr := window.NewTool(&fakeStore{fail: true}, 1, &window.ToolState{}, slog.New(slog.DiscardHandler)).Run(context.Background(), fantasy.ToolCall{Input: `{"before":"5"}`})
	if runErr != nil && !res.IsError {
		t.Fatal(runErr)
	}
	if !res.IsError {
		t.Errorf("a failing store must surface as an error result: %+v", res)
	}
}

// Her own messages carry the bot flag on real Discord: they are hers, not
// another bot's, and stay in the window as assistant turns.
func TestHerOwnBotFlaggedMessagesStayInTheWindow(t *testing.T) {
	if window.IsOtherBot(true, true, false) || !window.IsOtherBot(false, true, false) || window.IsOtherBot(false, false, true) {
		t.Error("classification: own messages are hers, other bot accounts are not, webhooks are kept")
	}
	msgs := []window.Message{
		msg(10, annID, "ann", "hey"),
		{ID: 11, AuthorID: selfID, Author: "neroka", Content: "hi you", Self: true, OtherBot: true},
		msg(12, annID, "ann", "good"),
	}
	w := window.New(window.Config{Messages: 40, MaxChars: 6000}).Build(1, msgs)
	if got := renderText(w); got != "ann wrote: / hey | [neroka] hi you | ann wrote: / good | " {
		t.Errorf("turns: %q", got)
	}
}

// A failed lookup names Discord's reason and request id, like the image
// tools do, so the line can be quoted in a report or a search.
func TestToolReadFailureCarriesReasonAndRequestID(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	store := &fakeStore{fail: true}
	store.err = fmt.Errorf("read channel: %w", &rest.Error{
		Response: &http.Response{Header: http.Header{"Cf-Ray": []string{"79b4f0a1d2c3e5c4-LHR"}}},
	})
	tool := window.NewTool(store, 42, &window.ToolState{}, log)
	res, err := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"before":"105"}`})
	if err == nil && !res.IsError {
		t.Fatalf("the tool must fail: %+v", res)
	}
	var line map[string]any
	for l := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if unmarshalErr := json.Unmarshal([]byte(l), &entry); unmarshalErr != nil {
			t.Fatalf("log line: %q", l)
		}
		if entry["msg"] == "tool read failed" {
			line = entry
		}
	}
	if line == nil {
		t.Fatalf("no failure line: %s", buf.String())
	}
	reason, ok := line["reason"].(string)
	if !ok || !strings.Contains(reason, "read channel") {
		t.Errorf("reason: %v", line["reason"])
	}
	if line["request_id"] != "79b4f0a1d2c3e5c4-LHR" || line["before"] != "105" {
		t.Errorf("request id or before missing: %v", line)
	}
}

func storeErrorOf(f *fakeStore) error {
	if f.err != nil {
		return f.err
	}
	return errStore
}
