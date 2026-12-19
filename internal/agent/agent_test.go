package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/agent"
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
