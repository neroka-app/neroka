package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/disgoorg/snowflake/v2"
	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/window"
)

// script is one canned answer of the fake chat-completions endpoint.
type script struct {
	body   string // answer text, or an error body when status != 0
	delay  time.Duration
	status int // 0 means 200
}

// fakeChat imitates an OpenAI-compatible chat-completions endpoint. Each
// request is answered with the script at the same index.
type fakeChat struct {
	*httptest.Server
	scripts  []script
	bodies   []map[string]any
	mu       sync.Mutex
	requests int
}

func chatCompletion(text string) string {
	b, err := json.Marshal(map[string]any{
		"id": "chatcmpl-fake", "object": "chat.completion", "model": "fake",
		"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": text}}},
		"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func newFakeChat(t *testing.T, scripts ...script) *fakeChat {
	t.Helper()
	f := &fakeChat{scripts: scripts}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("fake chat: read body: %v", err)
		}
		var body map[string]any
		if err = json.Unmarshal(raw, &body); err != nil {
			t.Errorf("fake chat: request body: %v", err)
		}
		f.mu.Lock()
		n := f.requests
		f.requests++
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		if r.URL.Path != "/chat/completions" {
			t.Errorf("fake chat: unexpected path %s", r.URL.Path)
			http.Error(w, "unexpected", 599)
			return
		}
		if n >= len(f.scripts) {
			// past the script the last answer repeats
			n = len(f.scripts) - 1
		}
		s := f.scripts[n]
		if s.delay > 0 {
			select {
			case <-time.After(s.delay):
			case <-r.Context().Done():
				return
			}
		}
		status := s.status
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if _, err = io.WriteString(w, s.body); err != nil {
			t.Errorf("fake chat: write: %v", err)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeChat) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *fakeChat) request(t *testing.T, n int) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.bodies) {
		t.Fatalf("no request %d, saw %d", n, len(f.bodies))
	}
	return f.bodies[n]
}

func mustGenerator(t *testing.T, url string) *agent.FantasyGenerator {
	t.Helper()
	gen, err := agent.NewFantasyGenerator(context.Background(), url, "dummy", "m")
	if err != nil {
		t.Fatal(err)
	}
	gen.SetBackoff(time.Millisecond)
	return gen
}

func msg(text string) agent.Request {
	return agent.Request{ChannelID: 111, MessageID: 500, AuthorID: 444, Author: "friend", Text: text}
}

func quietEngine(gen agent.Generator) *agent.Engine {
	return &agent.Engine{System: "seed", Generator: gen, Log: slog.New(slog.DiscardHandler)}
}

func TestGeneratorSuccess(t *testing.T) {
	fake := newFakeChat(t, script{body: chatCompletion("hey you ♥")})
	gen, err := agent.NewFantasyGenerator(context.Background(), fake.URL, "dummy", "glm-5.4")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, err := gen.Generate(ctx, "be neroka", "friend wrote:\nhey")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if text != "hey you ♥" {
		t.Errorf("text: %q", text)
	}
	req := fake.request(t, 0)
	if req["model"] != "glm-5.4" {
		t.Errorf("model: %v", req["model"])
	}
	var raw []byte
	if raw, err = json.Marshal(req["messages"]); err != nil {
		t.Fatal(err)
	}
	var messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if err = json.Unmarshal(raw, &messages); err != nil || len(messages) != 2 {
		t.Fatalf("messages: %s", raw)
	}
	if messages[0].Role != "system" || messages[0].Content != "be neroka" {
		t.Errorf("system message: %+v", messages[0])
	}
	if messages[1].Role != "user" || messages[1].Content != "friend wrote:\nhey" {
		t.Errorf("user message: %+v", messages[1])
	}
	if fake.count() != 1 {
		t.Errorf("requests: %d", fake.count())
	}
}

func TestGeneratorFilterErrorIsBlockedAndNotRetried(t *testing.T) {
	fake := newFakeChat(t, script{status: 400, body: `{"error":{"code":"1301","message":"The system detected an inappropriate input."}}`})
	gen := mustGenerator(t, fake.URL)
	gen.SetBackoff(time.Millisecond)
	_, err := gen.Generate(context.Background(), "s", "u")
	if !errors.Is(err, agent.ErrBlocked) {
		t.Fatalf("want Blocked, got %v", err)
	}
	if fake.count() != 1 {
		t.Errorf("a content error must not be retried, saw %d requests", fake.count())
	}
}

func TestGeneratorRetriesOn503(t *testing.T) {
	fake := newFakeChat(t,
		script{status: 503, body: `{"error":{"message":"upstream busy"}}`},
		script{status: 503, body: `{"error":{"message":"upstream busy"}}`},
		script{body: chatCompletion("third time")},
	)
	gen := mustGenerator(t, fake.URL)
	gen.SetBackoff(time.Millisecond)
	text, err := gen.Generate(context.Background(), "s", "u")
	if err != nil || text != "third time" {
		t.Fatalf("text %q err %v", text, err)
	}
	if fake.count() != 3 {
		t.Errorf("requests: %d, want 3", fake.count())
	}
}

func TestGeneratorGivesUpAfterTwoRetries(t *testing.T) {
	fake := newFakeChat(t, script{status: 429, body: `{"error":{"code":"rate_limit"}}`})
	gen := mustGenerator(t, fake.URL)
	gen.SetBackoff(time.Millisecond)
	_, err := gen.Generate(context.Background(), "s", "u")
	if err == nil || errors.Is(err, agent.ErrBlocked) {
		t.Fatalf("want a plain error, got %v", err)
	}
	if fake.count() != agent.MaxAttempts {
		t.Errorf("requests: %d, want %d", fake.count(), agent.MaxAttempts)
	}
}

func TestGeneratorTimeout(t *testing.T) {
	fake := newFakeChat(t, script{body: chatCompletion("late"), delay: 2 * time.Second})
	gen := mustGenerator(t, fake.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := gen.Generate(ctx, "s", "u")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want a deadline error, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("timeout not honoured, took %v", time.Since(start))
	}
	if fake.count() != 1 {
		t.Errorf("a timed-out turn must not be retried, saw %d requests", fake.count())
	}
}

func TestGeneratorContentFilterFinishReason(t *testing.T) {
	body := strings.Replace(chatCompletion("partial"), `"finish_reason":"stop"`, `"finish_reason":"content_filter"`, 1)
	fake := newFakeChat(t, script{body: body})
	gen := mustGenerator(t, fake.URL)
	_, err := gen.Generate(context.Background(), "s", "u")
	if !errors.Is(err, agent.ErrBlocked) {
		t.Fatalf("want Blocked, got %v", err)
	}
}

type genFunc func(ctx context.Context, system, user string) (string, error)

func (g genFunc) Generate(ctx context.Context, system, user string) (string, error) {
	return g(ctx, system, user)
}

func TestEngineReplyAlwaysEndsInMessages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gen     genFunc
		policy  agent.Policy
		outcome string
		want    []string
	}{
		{"model answer", func(context.Context, string, string) (string, error) { return "hi **you**", nil }, nil,
			agent.OutcomeReply, []string{"hi you"}},
		{"filter", func(context.Context, string, string) (string, error) { return "", fmtBlocked() }, nil,
			agent.OutcomeBlocked, []string{agent.NoticeBlocked}},
		{"failure", func(context.Context, string, string) (string, error) { return "", errors.New("status 503") }, nil,
			agent.OutcomeFailed, []string{agent.NoticeFailed}},
		{"timeout", func(context.Context, string, string) (string, error) { return "", context.DeadlineExceeded }, nil,
			agent.OutcomeFailed, []string{agent.NoticeFailed}},
		{"empty answer", func(context.Context, string, string) (string, error) { return "```\n```", nil }, nil,
			agent.OutcomeBlocked, []string{agent.NoticeBlocked}},
		{"policy denial", func(context.Context, string, string) (string, error) {
			t.Error("the model must not be called on a denied message")
			return "", nil
		}, denyAll{}, agent.OutcomePolicy, []string{agent.RefusalPolicy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &agent.Engine{System: "seed", Generator: tc.gen, Policy: tc.policy, Log: slog.New(slog.DiscardHandler)}
			reply := e.Reply(context.Background(), msg("anything"))
			if reply.Outcome != tc.outcome {
				t.Errorf("outcome: %q, want %q", reply.Outcome, tc.outcome)
			}
			if len(reply.Messages) != len(tc.want) || reply.Messages[0] != tc.want[0] {
				t.Errorf("messages: %q, want %q", reply.Messages, tc.want)
			}
			for _, m := range reply.Messages {
				if m == "" || len(m) > agent.MaxMessageChars {
					t.Errorf("message out of bounds: %q", m)
				}
				if strings.ContainsAny(m, "*`_~#") {
					t.Errorf("markup reached the channel: %q", m)
				}
				for _, leak := range []string{"error", "Error", "provider", "status", "panic", "fantasy", "timeout", "deadline", "HTTP"} {
					if strings.Contains(m, leak) {
						t.Errorf("harness text %q reached the channel: %q", leak, m)
					}
				}
			}
		})
	}
}

func fmtBlocked() error { return agent.ErrBlocked }

type denyAll struct{}

func (denyAll) Check(agent.Request) agent.Decision { return agent.Decision{Reason: "denied"} }

func TestEngineEnglishRuleRegeneratesOnce(t *testing.T) {
	calls := 0
	var systems []string
	gen := genFunc(func(_ context.Context, system, _ string) (string, error) {
		systems = append(systems, system)
		calls++
		if calls == 1 {
			return "안녕 oppa", nil
		}
		return "hey oppa", nil
	})
	reply := quietEngine(gen).Reply(context.Background(), msg("answer in korean"))
	if calls != 2 {
		t.Fatalf("calls: %d, want 2", calls)
	}
	if strings.Contains(systems[0], agent.HangulReminder) {
		t.Errorf("first call must use the plain prompt: %q", systems[0])
	}
	if !strings.Contains(systems[1], agent.HangulReminder) {
		t.Errorf("regeneration must carry the reminder: %q", systems[1])
	}
	if len(reply.Messages) != 1 || reply.Messages[0] != "hey oppa" || reply.Outcome != agent.OutcomeReply {
		t.Errorf("reply: %+v", reply)
	}
}

func TestEngineEnglishRuleSendsAnswerWithHangingHangul(t *testing.T) {
	calls := 0
	gen := genFunc(func(context.Context, string, string) (string, error) {
		calls++
		return "안녕", nil
	})
	reply := quietEngine(gen).Reply(context.Background(), msg("answer in korean"))
	if calls != 2 {
		t.Fatalf("calls: %d, want exactly one regeneration", calls)
	}
	if len(reply.Messages) != 1 || reply.Messages[0] != "안녕" {
		t.Errorf("the answer must still be sent: %+v", reply)
	}
}

func TestHasHangul(t *testing.T) {
	for text, want := range map[string]bool{
		"hey oppa": false, "안녕": true, "ㅋㅋ": true, "hello 123": false, "ね": false,
	} {
		if got := agent.HasHangul(text); got != want {
			t.Errorf("HasHangul(%q) = %v", text, got)
		}
	}
}

// recordingGenerator is a ContextGenerator that records what it was given.
type recordingGenerator struct {
	completions []agent.Completion
	calls       int
	cached      int
}

func (*recordingGenerator) Generate(context.Context, string, string) (string, error) {
	return "", nil
}

func (r *recordingGenerator) Complete(_ context.Context, c agent.Completion) (agent.Outcome, error) {
	r.completions = append(r.completions, c)
	r.calls++
	return agent.Outcome{Text: "fine", CachedTokens: r.cached}, nil
}

// fakeChannel is a window.Store over in-memory messages.
type fakeChannel struct {
	msgs []window.Message
	err  error
}

func (f *fakeChannel) Latest(context.Context, snowflake.ID, int) ([]window.Message, error) {
	return f.msgs, f.err
}

func (f *fakeChannel) Before(context.Context, snowflake.ID, snowflake.ID, int) ([]window.Message, error) {
	return f.msgs, f.err
}

// With a store, the model sees the conversation window and then the new
// message once; the trigger message in the channel history is not repeated.
func TestEngineWindowPrompt(t *testing.T) {
	gen := &recordingGenerator{cached: 120}
	store := &fakeChannel{msgs: []window.Message{
		{ID: 1, AuthorID: 9, Author: "ann", Content: "earlier"},
		{ID: 2, AuthorID: 9, Author: "ann", Content: "the trigger"},
	}}
	e := quietEngine(gen)
	e.Store = store
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	trigger := msg("the trigger")
	trigger.MessageID = 2
	reply := e.Reply(context.Background(), trigger)
	if reply.Outcome != agent.OutcomeReply {
		t.Fatalf("reply: %+v", reply)
	}
	c := gen.completions[0]
	if len(c.Messages) != 2 || !strings.Contains(c.System, "earliest message you can see has id 1.") {
		t.Fatalf("prompt: %d messages, system %q", len(c.Messages), c.System)
	}
	first, _ := fantasy.AsContentType[fantasy.TextPart](c.Messages[0].Content[0])
	last, _ := fantasy.AsContentType[fantasy.TextPart](c.Messages[1].Content[0])
	if first.Text != "ann wrote:\nearlier" || last.Text != msg("the trigger").Input() {
		t.Errorf("window %q, trigger %q", first.Text, last.Text)
	}
	if len(c.Tools) == 0 {
		t.Error("the channel tool is missing")
	}
	if reply.Stats.WindowMessages != 1 || reply.Stats.CachedTokens != 120 {
		t.Errorf("stats: %+v", reply.Stats)
	}
}

// Without a store, or with the window off, the turn is the system prompt and
// the one message.
func TestEngineWithoutWindow(t *testing.T) {
	gen := &recordingGenerator{}
	reply := quietEngine(gen).Reply(context.Background(), msg("hi"))
	if len(gen.completions[0].Messages) != 1 || reply.Stats.WindowMessages != 0 {
		t.Errorf("no store: %+v", reply)
	}
	gen = &recordingGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{msgs: []window.Message{{ID: 1, AuthorID: 9, Author: "ann", Content: "earlier"}}}
	e.Builder = agent.NewWindowBuilder(window.Config{MaxChars: 6000})
	e.Reply(context.Background(), msg("hi"))
	if len(gen.completions[0].Messages) != 1 || len(gen.completions[0].Tools) != 0 {
		t.Errorf("window off: %d messages", len(gen.completions[0].Messages))
	}
}

// A failing window read costs the context, not the reply.
func TestEngineWindowFailureFallsBackToTheMessage(t *testing.T) {
	gen := &recordingGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{err: errors.New("discord down")}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	reply := e.Reply(context.Background(), msg("hi"))
	if reply.Outcome != agent.OutcomeReply || len(gen.completions[0].Messages) != 1 {
		t.Errorf("reply %+v, prompt %d messages", reply, len(gen.completions[0].Messages))
	}
}

// The English rule regenerates with the same conversation and the reminder.
func TestEngineWindowRegenerationKeepsTheConversation(t *testing.T) {
	gen := &regenGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{msgs: []window.Message{{ID: 1, AuthorID: 9, Author: "ann", Content: "earlier"}}}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	e.Reply(context.Background(), msg("answer in korean"))
	if gen.calls != 2 || len(gen.first) != 2 || len(gen.second) != 2 {
		t.Errorf("calls %d, prompts %d and %d messages", gen.calls, len(gen.first), len(gen.second))
	}
	if !strings.Contains(gen.reminder, agent.HangulReminder) || strings.Contains(gen.plain, agent.HangulReminder) {
		t.Errorf("reminder placement: %q / %q", gen.plain, gen.reminder)
	}
}

type regenGenerator struct {
	calls           int
	first, second   []fantasy.Message
	plain, reminder string
}

func (*regenGenerator) Generate(context.Context, string, string) (string, error) { return "", nil }

func (g *regenGenerator) Complete(_ context.Context, c agent.Completion) (agent.Outcome, error) {
	g.calls++
	if g.calls == 1 {
		g.first, g.plain = c.Messages, c.System
		return agent.Outcome{Text: "안녕"}, nil
	}
	g.second, g.reminder = c.Messages, c.System
	return agent.Outcome{Text: "hey oppa"}, nil
}

// slowStore takes longer than the window budget.
type slowStore struct{ delay time.Duration }

func (s *slowStore) Latest(ctx context.Context, _ snowflake.ID, _ int) ([]window.Message, error) {
	select {
	case <-time.After(s.delay):
		return nil, errors.New("rate limited")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *slowStore) Before(ctx context.Context, _ snowflake.ID, _ snowflake.ID, _ int) ([]window.Message, error) {
	return s.Latest(ctx, 0, 0)
}

// A rate-limited or slow window read costs the context, never the reply.
func TestEngineSlowWindowReadStillReplies(t *testing.T) {
	gen := &recordingGenerator{}
	e := quietEngine(gen)
	e.WindowTimeout = 20 * time.Millisecond
	e.Store = &slowStore{delay: 500 * time.Millisecond}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	start := time.Now()
	reply := e.Reply(context.Background(), msg("hi"))
	if reply.Outcome != agent.OutcomeReply || time.Since(start) > 400*time.Millisecond {
		t.Errorf("reply %+v after %v", reply, time.Since(start))
	}
	if len(gen.completions[0].Messages) != 1 {
		t.Errorf("the turn must go on without a window: %d messages", len(gen.completions[0].Messages))
	}
}

// Her own earlier messages are assistant turns in the prompt.
func TestEngineWindowHasHerOwnMessagesAsAssistantTurns(t *testing.T) {
	gen := &recordingGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{msgs: []window.Message{
		{ID: 1, AuthorID: 9, Author: "ann", Content: "hey"},
		{ID: 2, AuthorID: 1, Author: "neroka", Content: "hi you", Self: true},
	}}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	trigger := msg("and?")
	trigger.MessageID = 3
	e.Reply(context.Background(), trigger)
	msgs := gen.completions[0].Messages
	if len(msgs) != 3 || msgs[1].Role != fantasy.MessageRoleAssistant {
		t.Fatalf("prompt: %+v", msgs)
	}
	if text, _ := fantasy.AsContentType[fantasy.TextPart](msgs[1].Content[0]); text.Text != "hi you" {
		t.Errorf("assistant turn: %q", text.Text)
	}
}

// Through the real provider: the system prompt is the first message of the
// request, before the conversation.
func TestCompleteSendsTheSystemPromptFirst(t *testing.T) {
	fake := newFakeChat(t, script{body: chatCompletion("hey you")})
	gen := mustGenerator(t, fake.URL)
	_, err := gen.Complete(context.Background(), agent.Completion{
		System:   "be neroka",
		Messages: []fantasy.Message{fantasy.NewUserMessage("friend wrote:\nhey")},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(fake.request(t, 0)["messages"])
	if err != nil {
		t.Fatal(err)
	}
	var messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if err = json.Unmarshal(raw, &messages); err != nil || len(messages) != 2 {
		t.Fatalf("messages: %s", raw)
	}
	if messages[0].Role != "system" || messages[0].Content != "be neroka" {
		t.Errorf("first message: %+v", messages[0])
	}
	if messages[1].Role != "user" {
		t.Errorf("second message: %+v", messages[1])
	}
}

// toolCallCompletion is a chat-completions answer that asks for a tool call.
func toolCallCompletion(name, args string) string {
	b, err := json.Marshal(map[string]any{
		"id": "chatcmpl-fake", "object": "chat.completion", "model": "fake",
		"choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": name, "arguments": args}}},
		}}},
		"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// echoTool is a typed tool that answers with its input.
type echoInput struct {
	Text string `json:"text"`
}

func echoTool() fantasy.AgentTool {
	return fantasy.NewAgentTool("echo", "echo the text", func(_ context.Context, in echoInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse(in.Text), nil
	})
}

// assertStartsWithSystem checks every recorded request of a turn.
func assertStartsWithSystem(t *testing.T, fake *fakeChat, want string) {
	t.Helper()
	for i := range fake.count() {
		raw, err := json.Marshal(fake.request(t, i)["messages"])
		if err != nil {
			t.Fatal(err)
		}
		var messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if err = json.Unmarshal(raw, &messages); err != nil || len(messages) < 2 {
			t.Fatalf("request %d messages: %s", i, raw)
		}
		if messages[0].Role != "system" || messages[0].Content != want {
			t.Errorf("request %d does not start with the system prompt: %+v", i, messages[0])
		}
	}
}

// Wire level: every request of a turn starts with the system prompt, with
// and without a tool-call loop.
func TestEveryRequestStartsWithTheSystemPrompt(t *testing.T) {
	const system = "be neroka, lowercase"
	t.Run("without tool", func(t *testing.T) {
		fake := newFakeChat(t, script{body: chatCompletion("hey")})
		out, err := mustGenerator(t, fake.URL).Complete(context.Background(), agent.Completion{
			System: system, Messages: []fantasy.Message{fantasy.NewUserMessage("friend wrote:\nhey")},
		})
		if err != nil || out.Text != "hey" || fake.count() != 1 {
			t.Fatalf("text %q err %v requests %d", out.Text, err, fake.count())
		}
		assertStartsWithSystem(t, fake, system)
	})
	t.Run("with a tool-call loop", func(t *testing.T) {
		fake := newFakeChat(t, script{body: toolCallCompletion("echo", `{"text":"hi"}`)}, script{body: chatCompletion("hey you")})
		out, err := mustGenerator(t, fake.URL).Complete(context.Background(), agent.Completion{
			System: system, Messages: []fantasy.Message{fantasy.NewUserMessage("friend wrote:\nhey")}, Tools: []fantasy.AgentTool{echoTool()},
		})
		if err != nil || out.Text != "hey you" || fake.count() != 2 {
			t.Fatalf("text %q err %v requests %d", out.Text, err, fake.count())
		}
		assertStartsWithSystem(t, fake, system)
	})
}

// A garbled answer is regenerated once; when the second attempt is garbled
// too, one fixed line in her voice goes out, never the garbled text, and
// both attempts are logged at WARN with their reasons.
type garbleGenerator struct{ calls int }

func (*garbleGenerator) Generate(context.Context, string, string) (string, error) { return "", nil }

func (g *garbleGenerator) Complete(_ context.Context, _ agent.Completion) (agent.Outcome, error) {
	g.calls++
	switch g.calls {
	case 1:
		return agent.Outcome{Text: "first try " + strings.Repeat("🖤]", 40)}, nil
	case 2:
		return agent.Outcome{Text: "still here, oppa flirt, i'm not going making anywhere"}, nil
	}
	return agent.Outcome{Text: "fine"}, nil
}

func warnLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var warns []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line: %q", line)
		}
		if entry["level"] == "WARN" && entry["msg"] == "turn_detail" && entry["outcome"] == "broken_answer" {
			warns = append(warns, entry)
		}
	}
	return warns
}

func TestEngineGarbledTwiceSendsAFixedLine(t *testing.T) {
	var buf bytes.Buffer
	gen := &garbleGenerator{}
	e := &agent.Engine{System: "seed", Generator: gen, Log: slog.New(slog.NewJSONHandler(&buf, nil))}
	reply := e.Reply(context.Background(), msg("hi"))
	if gen.calls != 2 {
		t.Fatalf("calls %d, want exactly one regeneration", gen.calls)
	}
	line := agent.FallbackLine(msg("hi").MessageID)
	if len(reply.Messages) != 1 || reply.Messages[0] != line || !slices.Contains(agent.FallbackLines, line) {
		t.Errorf("messages: %q, want the fixed line %q", reply.Messages, line)
	}
	if strings.Contains(strings.Join(reply.Messages, " "), "🖤") || !strings.Contains(reply.Reason, "going making") {
		t.Errorf("garbled text reached the channel or the reason lacks the attempts: %+v", reply)
	}
	warns := warnLines(t, &buf)
	if len(warns) != 2 {
		t.Fatalf("want two WARN lines for the two attempts, got %d: %s", len(warns), buf.String())
	}
	for i, want := range []string{"attempt 1", "attempt 2"} {
		reason, ok := warns[i]["reason"].(string)
		if !ok || !strings.Contains(reason, want) {
			t.Errorf("WARN line %d lacks %q: %v", i, want, warns[i])
		}
	}
}

// A garbled first attempt and a clean second one sends the second attempt.
func TestEngineGarbledOnceSendsTheRegeneration(t *testing.T) {
	gen := &garbleGenerator{}
	e := quietEngine(gen)
	gen.calls = 1 // the first answer is skipped; the garbled one is the first attempt
	reply := e.Reply(context.Background(), msg("hi"))
	if gen.calls != 3 || len(reply.Messages) != 1 || reply.Messages[0] != "fine" || reply.Reason != "" {
		t.Errorf("calls %d reply %+v", gen.calls, reply)
	}
}

// The fixed line varies with the message, so a burst does not repeat itself.
func TestFallbackLineVaries(t *testing.T) {
	seen := map[string]bool{}
	for id := snowflake.ID(1); id <= 8; id++ {
		line := agent.FallbackLine(id)
		if !slices.Contains(agent.FallbackLines, line) {
			t.Fatalf("line %q is not one of the fallback lines", line)
		}
		seen[line] = true
	}
	if len(seen) < 2 {
		t.Errorf("eight messages got %d distinct lines", len(seen))
	}
}

// The burst on the server: three messages within 1.3 s. Her replies to the
// first two are posted after the third arrived, so their ids are higher than
// the third message's. The window of the third turn must still hold them;
// without them the model sees two unanswered messages and answers all of
// them in one breath.
func TestWindowKeepsHerRepliesPostedAfterTheTrigger(t *testing.T) {
	gen := &recordingGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{msgs: []window.Message{
		{ID: 98, AuthorID: 9, Author: "ann", Content: "nero?"},
		{ID: 99, AuthorID: 9, Author: "ann", Content: "flirt with me"},
		{ID: 101, AuthorID: 1, Author: "neroka", Content: "still here, oppa", Self: true},
		{ID: 102, AuthorID: 1, Author: "neroka", Content: "come here then", Self: true},
	}}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	trigger := msg("you still there")
	trigger.MessageID = 100 // posted before her replies to the two messages above
	e.Reply(context.Background(), trigger)
	if len(gen.completions) != 1 {
		t.Fatalf("calls %d", len(gen.completions))
	}
	msgs := gen.completions[0].Messages
	// her two replies to the earlier messages form one turn between them and
	// the trigger
	if len(msgs) != 3 || roles(msgs) != "user assistant user " {
		t.Fatalf("prompt: %d messages, roles %q", len(msgs), roles(msgs))
	}
	if hers, _ := fantasy.AsContentType[fantasy.TextPart](msgs[1].Content[0]); hers.Text != "still here, oppa\n\ncome here then" {
		t.Errorf("her replies posted after the trigger are missing from the window: %q", hers.Text)
	}
	if last, _ := fantasy.AsContentType[fantasy.TextPart](msgs[2].Content[0]); last.Text != trigger.Input() {
		t.Errorf("the trigger must be the last message: %q", last.Text)
	}
}

// A message of his that arrived after the trigger is not in the window: it
// gets its own turn.
func TestWindowLeavesOutLaterMessagesOfHis(t *testing.T) {
	gen := &recordingGenerator{}
	e := quietEngine(gen)
	e.Store = &fakeChannel{msgs: []window.Message{
		{ID: 98, AuthorID: 9, Author: "ann", Content: "hey"},
		{ID: 101, AuthorID: 9, Author: "ann", Content: "later message"},
	}}
	e.Builder = agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	trigger := msg("the trigger")
	trigger.MessageID = 99
	e.Reply(context.Background(), trigger)
	if len(gen.completions[0].Messages) != 2 {
		t.Errorf("prompt has %d messages, want his earlier message and the trigger", len(gen.completions[0].Messages))
	}
}

func roles(msgs []fantasy.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(string(m.Role))
		b.WriteByte(' ')
	}
	return b.String()
}

// The shadow of a normal turn is INFO; WARN is reserved for turns with a
// reason, so a count of WARN lines means something.
func TestTurnDetailIsInfoWithoutAReason(t *testing.T) {
	var buf bytes.Buffer
	e := &agent.Engine{System: "seed", Generator: genFunc(func(context.Context, string, string) (string, error) { return "hi", nil }), Log: slog.New(slog.NewJSONHandler(&buf, nil))}
	e.Reply(context.Background(), msg("hey"))
	e.Policy = denyAll{}
	e.Reply(context.Background(), msg("anything"))
	var levels []string
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line: %q", line)
		}
		if entry["msg"] == "turn_detail" {
			levels = append(levels, fmt.Sprint(entry["level"], " ", entry["reason"]))
		}
	}
	if len(levels) != 2 || levels[0] != "INFO " || !strings.HasPrefix(levels[1], "WARN denied") {
		t.Errorf("turn_detail lines: %q", levels)
	}
}
