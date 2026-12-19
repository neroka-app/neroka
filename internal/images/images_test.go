package images_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/images"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

const (
	story   = "A camera propped on a low wall with a timer took the photo, the device outside the frame."
	plan    = `{"prompt": "The woman from the reference image stands on a rooftop. ` + story + `", "aspect_ratio": "3:4"}`
	verdict = `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded": false, "summary": "A woman on a rooftop."}`
)

var channel = snowflake.ID(42)

// captionLines are the fixed captions of a sent picture.
var captionLines = []string{"here you go, oppa", "what do you think?", "took it just for you", "there. all mine"}

// captionOf reads the caption out of a recorded file event.
func captionOf(event string) string {
	_, caption, _ := strings.Cut(strings.TrimPrefix(event, "file: "), "|")
	return caption
}

// ackLines are the fixed acknowledgements of a picture.
var ackLines = []string{
	"one sec, oppa, getting my camera",
	"give me a minute, i'll be right back with it",
	"hold on, this takes a moment",
	"on it. a picture takes a minute or two",
	"wait right there, oppa",
}

// poster records what the harness posts, in order.
type poster struct {
	mu     sync.Mutex
	events []string
	bytes  [][]byte
}

func (p *poster) Say(_ context.Context, _ snowflake.ID, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, "say: "+text)
	return nil
}

func (p *poster) File(_ context.Context, _ snowflake.ID, name string, data []byte, caption string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, "file: "+name+"|"+caption)
	p.bytes = append(p.bytes, data)
	return nil
}

func (p *poster) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

// putter records the deadline moves of a turn.
type putter struct{ work []time.Duration }

func (p *putter) Put(d time.Duration) { p.work = append(p.work, d) }

type rig struct {
	kit  *images.Toolkit
	post *poster
	fake *tooltest.Fake
	core *tools.Core
	tree *assets.Tree
}

func wired(t *testing.T, chat []tooltest.ChatStep, pics []tooltest.ImageStep, rule tools.Rule) *rig {
	t.Helper()
	f := tooltest.New(t, chat, pics)
	core := tools.NewCore(tools.Config{APIKey: "test-key", BaseURL: f.URL, DataDir: t.TempDir(), DailyCapUSD: 5}, rule)
	core.Client.SetBackoff(0)
	tree, _ := tooltest.Tree(t)
	post := &poster{}
	return &rig{post: post, fake: f, core: core, tree: tree, kit: images.New(core, loupe.New(core, tree.Loupe), tree, post, slog.New(slog.DiscardHandler))}
}

// run calls a tool of the rig as fantasy would, with a fresh turn state.
func (r *rig) run(t *testing.T, name, input string) (fantasy.ToolResponse, bool, *putter) {
	t.Helper()
	put := &putter{}
	ctx := agent.WithBudget(t.Context(), put)
	list, state := r.kit.Tools(ctx, agent.Request{ChannelID: channel, MessageID: snowflake.ID(7)})
	for _, tool := range list {
		if tool.Info().Name == name {
			res, err := tool.Run(ctx, fantasy.ToolCall{ID: "c1", Name: name, Input: input})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return res, state.Posted, put
		}
	}
	t.Fatalf("tool %s is not registered", name)
	return fantasy.ToolResponse{}, false, nil
}

func good() []tooltest.ChatStep {
	return []tooltest.ChatStep{{Content: plan}, {Content: verdict}}
}

func picture() tooltest.ImageStep {
	return tooltest.ImageStep{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09", RequestID: "img-1"}
}

func TestToolsRegistered(t *testing.T) {
	r := wired(t, nil, nil, tooltest.Rule{})
	list, _ := r.kit.Tools(context.Background(), agent.Request{ChannelID: channel})
	names := make([]string, 0, len(list))
	described := make([]string, 0, len(list))
	for _, tool := range list {
		names = append(names, tool.Info().Name)
		described = append(described, tool.Info().Description)
	}
	if !slices.Equal(names, []string{"take_a_picture", "look_at_image", "restyle_image"}) {
		t.Fatalf("tools %v", names)
	}
	for i, want := range []string{"Never describe your face", "id his message shows", "note"} {
		if !strings.Contains(described[i], want) {
			t.Errorf("%s description lacks %q: %q", names[i], want, described[i])
		}
	}
}

// turn runs a tool as run does and returns what the turn state says.
func (r *rig) turn(t *testing.T, name, input string) *agent.TurnState {
	t.Helper()
	list, state := r.kit.Tools(agent.WithBudget(t.Context(), &putter{}), agent.Request{ChannelID: channel, MessageID: snowflake.ID(7)})
	for _, tool := range list {
		if tool.Info().Name == name {
			if _, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "c1", Name: name, Input: input}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return state
		}
	}
	t.Fatalf("tool %s is not registered", name)
	return nil
}

// The outcome of a turn names what the tool delivered: a picture, a
// description, a refusal with its reason, or a failure.
func TestOutcomeNamesWhatTheToolDelivered(t *testing.T) {
	down := tooltest.ImageStep{Status: 500, Body: `{"error":{"message":"upstream"}}`}
	for _, tc := range []struct {
		name    string
		chat    []tooltest.ChatStep
		images  []tooltest.ImageStep
		rule    tooltest.Rule
		spent   float64
		input   string
		outcome string
	}{
		{name: "a picture", chat: good(), images: []tooltest.ImageStep{picture()}, input: `{"wish":"me on a rooftop"}`, outcome: agent.OutcomePicture},
		{name: "a refusal by the hard rule", rule: tooltest.Rule{Terms: []string{"school"}}, input: `{"wish":"kiss me behind the school gym"}`, outcome: agent.OutcomeRefusal},
		{name: "a refusal by the day's cap", spent: 5, input: `{"wish":"me on a rooftop"}`, outcome: agent.OutcomeRefusal},
		{name: "a refusal by the provider", chat: good(), images: []tooltest.ImageStep{{Status: http.StatusForbidden, Body: `{"error":{"code":"content_filter","message":"blocked"}}`}},
			input: `{"wish":"me on a rooftop"}`, outcome: agent.OutcomeRefusal},
		{name: "a failure at the provider", chat: good(), images: []tooltest.ImageStep{down, down, down}, input: `{"wish":"me on a rooftop"}`, outcome: agent.OutcomeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := wired(t, tc.chat, tc.images, tc.rule)
			if tc.spent > 0 {
				if err := r.core.Record(tools.Entry{Tool: "mimic", Kind: tools.KindImage, CostUSD: tc.spent, CostKnown: true}); err != nil {
					t.Fatal(err)
				}
			}
			state := r.turn(t, "take_a_picture", tc.input)
			if !state.Posted || state.Outcome != tc.outcome {
				t.Fatalf("the turn posted %v with outcome %q; want %q", state.Posted, state.Outcome, tc.outcome)
			}
		})
	}
}

func TestTakeAPictureAcknowledgesThenSends(t *testing.T) {
	r := wired(t, good(), []tooltest.ImageStep{picture()}, tooltest.Rule{})
	res, posted, put := r.run(t, "take_a_picture", `{"wish":"me on a rooftop","say":"One **sec**, Oppa!\nmore"}`)
	events := r.post.got()
	if len(events) != 2 || events[0] != "say: one sec, oppa!" || !strings.HasPrefix(events[1], "file: photobooth-") || !slices.Contains(captionLines, captionOf(events[1])) {
		t.Fatalf("events %v", events)
	}
	if !posted || !res.StopTurn {
		t.Errorf("the turn must end after the picture: posted %v, %+v", posted, res)
	}
	if len(put.work) != 1 || put.work[0] != agent.ImageWork {
		t.Errorf("deadline moves %v", put.work)
	}
	if r.fake.ImageCalls() != 1 || len(r.post.bytes) != 1 || !bytes.Equal(r.post.bytes[0], tooltest.JPEG(8, 8)) {
		t.Error("the picture was not made or not sent as it was checked")
	}
	// the same wish again: no second picture
	r.post.events = nil
	r.run(t, "take_a_picture", `{"wish":"me on a rooftop at golden hour, smiling"}`)
	events = r.post.got()
	if r.fake.ImageCalls() != 1 || len(events) != 2 || events[1] != "say: i just sent you that one, oppa, it's right up there" {
		t.Errorf("a repeated wish: %d images, events %v", r.fake.ImageCalls(), events)
	}
}

func TestAcknowledgementIsFixedAndPlainWhenTheModelGivesNone(t *testing.T) {
	// no say, or a say that is a tool call rendered as text: one of the fixed lines
	for _, in := range []string{`{"wish":"me on a rooftop"}`, `{"wish":"me on a rooftop","say":"take_a_picture{\"say\":\"climbing up for you\"}"}`} {
		r := wired(t, good(), []tooltest.ImageStep{picture()}, tooltest.Rule{})
		r.run(t, "take_a_picture", in)
		events := r.post.got()
		if len(events) != 2 || !strings.HasPrefix(events[0], "say: ") || strings.ToLower(events[0]) != events[0] || !slices.Contains(ackLines, strings.TrimPrefix(events[0], "say: ")) {
			t.Fatalf("%s: events %v", in, events)
		}
	}
}

func TestPolicyAndCapEndInOneLine(t *testing.T) {
	r := wired(t, nil, nil, tooltest.Rule{Terms: []string{"school"}})
	r.run(t, "take_a_picture", `{"wish":"kiss me behind the school gym"}`)
	events := r.post.got()
	if len(events) != 2 || !strings.HasPrefix(events[1], "say: no picture this time, oppa: ") || !strings.Contains(events[1], "hard rule") || r.fake.Chats() != 0 {
		t.Fatalf("policy: %v", events)
	}
	r = wired(t, nil, nil, tooltest.Rule{})
	if err := r.core.Record(tools.Entry{Tool: "mimic", Kind: tools.KindImage, CostUSD: 5, CostKnown: true}); err != nil {
		t.Fatal(err)
	}
	r.run(t, "take_a_picture", `{"wish":"me on a rooftop"}`)
	events = r.post.got()
	if len(events) != 2 || !strings.Contains(events[1], "cap") || r.fake.Chats() != 0 {
		t.Fatalf("cap: %v", events)
	}
}

func TestLookAtImage(t *testing.T) {
	r := wired(t, []tooltest.ChatStep{{Content: "A woman on a bench."}}, nil, tooltest.Rule{})
	if err := r.core.Store.KeepInbound("123", "p.jpg", tooltest.JPEG(4, 4)); err != nil {
		t.Fatal(err)
	}
	res, posted, put := r.run(t, "look_at_image", `{"image":"123","question":"where is she?","say":""}`)
	if res.StopTurn || posted || res.Content != "A woman on a bench." {
		t.Errorf("look: %+v posted %v", res, posted)
	}
	if events := r.post.got(); len(events) != 1 || !strings.HasPrefix(events[0], "say: ") || len(put.work) != 1 {
		t.Errorf("events %v, deadline moves %v", events, put.work)
	}
	// an id that is not at hand: no acknowledgement, the model is told
	r.post.events = nil
	res, posted, _ = r.run(t, "look_at_image", `{"image":"999"}`)
	if posted || res.StopTurn || len(r.post.got()) != 0 || !strings.Contains(res.Content, "not at hand") {
		t.Errorf("missing picture: %+v events %v", res, r.post.got())
	}
}

func TestRestyleUsesHerLastPicture(t *testing.T) {
	r := wired(t, append(good(), tooltest.ChatStep{Content: plan}, tooltest.ChatStep{Content: verdict}), []tooltest.ImageStep{picture(), picture()}, tooltest.Rule{})
	r.run(t, "take_a_picture", `{"wish":"me on a rooftop"}`)
	r.post.events = nil
	res, posted, _ := r.run(t, "restyle_image", `{"image":"mine","note":"at night"}`)
	events := r.post.got()
	if !posted || !res.StopTurn || len(events) != 2 || !strings.HasPrefix(events[1], "file: mimic-") {
		t.Fatalf("restyle: %+v events %v", res, events)
	}
	user := r.fake.ChatRequests()[2].Messages[1].Text()
	if !strings.Contains(user, "note at night") {
		t.Errorf("the note did not reach the plan model: %q", user)
	}
}

func TestReasonLineIsShortAndPlain(t *testing.T) {
	r := wired(t, nil, nil, tooltest.Rule{Terms: []string{"school"}})
	for _, wish := range []string{"school", "school"} {
		r.run(t, "take_a_picture", `{"wish":"`+wish+`"}`)
	}
	events := r.post.got()
	line := strings.TrimPrefix(events[len(events)-1], "say: ")
	if strings.ToLower(line) != line || len([]rune(line)) > 400 {
		t.Errorf("reason line %q", line)
	}
}
