package agent_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/neroka-app/neroka/internal/agent"
)

// noteGenerator answers with fixed text and runs every tool of the
// completion, as the agent loop would, so a tool can report to its state.
type noteGenerator struct {
	system string
	tools  int
	text   string
}

func (g *noteGenerator) Generate(_ context.Context, _, _ string) (string, error) { return g.text, nil }

func (g *noteGenerator) Complete(ctx context.Context, c agent.Completion) (agent.Outcome, error) {
	g.system, g.tools = c.System, len(c.Tools)
	for _, tool := range c.Tools {
		if _, err := tool.Run(ctx, fantasy.ToolCall{ID: "1", Name: tool.Info().Name, Input: "{}"}); err != nil {
			return agent.Outcome{}, err
		}
	}
	return agent.Outcome{Text: g.text}, nil
}

// pictureKit offers one tool that reports a posted result when told to,
// and remembers the input it was run with.
type pictureKit struct {
	post   bool
	called string
	inputs []string
}

func (k *pictureKit) Call(_ context.Context, _ agent.Request, name, input string) (*agent.TurnState, fantasy.ToolResponse, error) {
	k.called = name
	k.inputs = append(k.inputs, input)
	return &agent.TurnState{Posted: true}, fantasy.ToolResponse{Type: "text"}, nil
}

func (k *pictureKit) Tools(_ context.Context, _ agent.Request) ([]fantasy.AgentTool, *agent.TurnState) {
	state := &agent.TurnState{}
	return []fantasy.AgentTool{fantasy.NewAgentTool("take_a_picture", "make a picture", func(_ context.Context, _ struct{}, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
		state.Posted = k.post
		k.inputs = append(k.inputs, call.Input)
		return fantasy.ToolResponse{Type: "text"}, nil
	})}, state
}

var picRequest = agent.Request{Text: "send me a pic of you", Author: "ann", ChannelID: 1, MessageID: 2}

func TestPictureAskedWhileToolsAreOff(t *testing.T) {
	gen := &noteGenerator{text: "sure thing"}
	reply := (&agent.Engine{System: "s", Generator: gen}).Reply(context.Background(), picRequest)
	if !slices.Equal(reply.Messages, []string{agent.NoticeImagesOff}) || reply.Outcome != agent.OutcomeOff {
		t.Fatalf("reply %+v", reply)
	}
	if reply = (&agent.Engine{System: "s", Generator: gen}).Reply(context.Background(), agent.Request{Text: "hey you", Author: "ann"}); reply.Outcome != agent.OutcomeReply {
		t.Fatalf("an ordinary message: %+v", reply)
	}
	for _, text := range []string{"take a picture", "look at this photo", "draw me something", "that IMAGE", "a picnic basket"} {
		if got := agent.WantsPicture(text); got != (text != "a picnic basket") {
			t.Errorf("%q wants picture: %v", text, got)
		}
	}
}

func TestImageNoteAndToolsReachTheModel(t *testing.T) {
	gen := &noteGenerator{text: "one sec"}
	// not a wish for a picture: an unanswered one would be ordered by the harness
	reply := (&agent.Engine{System: "s", Generator: gen, Toolkit: &pictureKit{}}).Reply(context.Background(), agent.Request{Text: "what are you up to", Author: "ann"})
	if !strings.Contains(gen.system, agent.ImageNote) || !strings.HasPrefix(gen.system, "s\n\n") || gen.tools != 1 {
		t.Errorf("system %q, tools %d", gen.system, gen.tools)
	}
	if !slices.Equal(reply.Messages, []string{"one sec"}) {
		t.Errorf("reply %+v", reply)
	}
}

func TestToolCallWrittenAsTextIsRunAllTheSame(t *testing.T) {
	for _, tc := range []struct{ text, input string }{
		{`take_a_picture:{"say":"one sec","wish":"me on a rooftop"}`, `{"say":"one sec","wish":"me on a rooftop"}`},
		{"take_a_picture({\"wish\": \"me on a rooftop\", \"say\": \"one sec\"})", `{"wish": "me on a rooftop", "say": "one sec"}`},
		{"<take_a_picture>\n{\"wish\":\"me on a rooftop\"}\n</take_a_picture>", `{"wish":"me on a rooftop"}`},
		{"take_a_picture\n{\"wish\":\"me on a rooftop\"}", `{"wish":"me on a rooftop"}`},
		{`take_a_picture{"wish":"me on a rooftop"}`, `{"wish":"me on a rooftop"}`},
		{`{"tool":"take_a_picture","say":"one sec","wish":"me on a rooftop"}`, `{"say":"one sec","wish":"me on a rooftop"}`},
	} {
		kit := &pictureKit{}
		// the generator offers no tool, so the loop cannot have run one
		reply := (&agent.Engine{System: "s", Generator: &plainGenerator{tc.text}, Toolkit: kit}).Reply(context.Background(), picRequest)
		if kit.called != "take_a_picture" || len(kit.inputs) != 1 || kit.inputs[0] != tc.input || len(reply.Messages) != 0 || reply.Outcome != agent.OutcomeTool {
			t.Errorf("%q: called %q with %q, reply %+v", tc.text, kit.called, kit.inputs, reply)
		}
	}
	if call, ok := agent.TextualCall("  look_at_image: {\"image\":\"123\"}\n"); !ok || call.Name != "look_at_image" || call.Input == "" {
		t.Errorf("textual call not recognised: %+v %v", call, ok)
	}
	if _, ok := agent.TextualCall("sure, one sec"); ok {
		t.Error("an ordinary answer was taken for a tool call")
	}
}

// talkGenerator answers with fixed text and runs no tool.
type talkGenerator struct{ text string }

func (g *talkGenerator) Generate(context.Context, string, string) (string, error) { return g.text, nil }

func (g *talkGenerator) Complete(context.Context, agent.Completion) (agent.Outcome, error) {
	return agent.Outcome{Text: g.text}, nil
}

func TestPictureWishAnsweredWithTalkAloneIsOrderedByTheHarness(t *testing.T) {
	for _, tc := range []struct {
		name, text, answer, wish, say string
		ordered                       bool
	}{
		{"her line goes with it", "neroka, take a picture of yourself on a rooftop at golden hour",
			"you just want me climbing a fire escape for the aesthetic, admit it ♥",
			"on a rooftop at golden hour", "you just want me climbing a fire escape for the aesthetic, admit it ♥", true},
		{"a claim that it failed is not her line", "take a picture of yourself at the beach",
			"the photo booth is being stubborn rn, it won't take the shot for me", "at the beach", "", true},
		{"nothing left of the wish", "can you send a pic?", "one sec", "surprise me: your pick of place and mood", "one sec", true},
		{"a malformed call is not her line", "take a picture of yourself on a rooftop at golden hour",
			"take_a_picture [say: \"one sec\"] [wish: \"me on a rooftop\"]", "on a rooftop at golden hour", "", true},
		{"a question about pictures", "did you take a picture yesterday?", "at the beach", "", "", false},
		{"a negation", "don't take a picture now", "fine, none", "", "", false},
		{"small talk", "what are you up to tonight?", "not much", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kit := &pictureKit{post: true}
			reply := (&agent.Engine{System: "seed", Generator: &talkGenerator{text: tc.answer}, Toolkit: kit}).Reply(context.Background(),
				agent.Request{Text: tc.text, Author: "ann", ChannelID: 1, MessageID: 2})
			if !tc.ordered {
				if kit.called != "" || reply.Outcome != agent.OutcomeReply {
					t.Fatalf("no picture was asked for; the harness ran %q, outcome %q", kit.called, reply.Outcome)
				}
				return
			}
			want, err := json.Marshal(struct {
				Wish string `json:"wish"`
				Say  string `json:"say"`
			}{tc.wish, tc.say})
			if err != nil {
				t.Fatal(err)
			}
			if kit.called != "take_a_picture" || len(kit.inputs) != 1 || kit.inputs[0] != string(want) || reply.Outcome != agent.OutcomeTool {
				t.Fatalf("called %q with %q; want take_a_picture with %s and outcome %q", kit.called, kit.inputs, want, reply.Outcome)
			}
		})
	}
}

// plainGenerator returns fixed text and offers no tools.
type plainGenerator struct{ text string }

func (g *plainGenerator) Generate(context.Context, string, string) (string, error) {
	return g.text, nil
}

func TestPostedResultSendsNoModelText(t *testing.T) {
	gen := &noteGenerator{text: "the model talks after the tool"}
	reply := (&agent.Engine{System: "s", Generator: gen, Toolkit: &pictureKit{post: true}}).Reply(context.Background(), picRequest)
	if len(reply.Messages) != 0 || reply.Outcome != agent.OutcomeTool {
		t.Fatalf("reply %+v", reply)
	}
}
