package agent_test

import (
	"context"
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

// pictureKit offers one tool that reports a posted result when told to.
type pictureKit struct {
	post   bool
	called string
}

func (k *pictureKit) Call(_ context.Context, _ agent.Request, name, _ string) (*agent.TurnState, fantasy.ToolResponse, error) {
	k.called = name
	return &agent.TurnState{Posted: true}, fantasy.ToolResponse{Type: "text"}, nil
}

func (k *pictureKit) Tools(_ context.Context, _ agent.Request) ([]fantasy.AgentTool, *agent.TurnState) {
	state := &agent.TurnState{}
	return []fantasy.AgentTool{fantasy.NewAgentTool("take_a_picture", "make a picture", func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		state.Posted = k.post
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
	reply := (&agent.Engine{System: "s", Generator: gen, Toolkit: &pictureKit{}}).Reply(context.Background(), picRequest)
	if !strings.Contains(gen.system, agent.ImageNote) || !strings.HasPrefix(gen.system, "s\n\n") || gen.tools != 1 {
		t.Errorf("system %q, tools %d", gen.system, gen.tools)
	}
	if !slices.Equal(reply.Messages, []string{"one sec"}) {
		t.Errorf("reply %+v", reply)
	}
}

func TestToolCallWrittenAsTextIsRunAllTheSame(t *testing.T) {
	kit := &pictureKit{}
	gen := &noteGenerator{text: `take_a_picture:{"say":"one sec","wish":"me on a rooftop"}`}
	// the generator offers no tool, so the loop cannot have run one
	reply := (&agent.Engine{System: "s", Generator: &plainGenerator{gen.text}, Toolkit: kit}).Reply(context.Background(), picRequest)
	if kit.called != "take_a_picture" || len(reply.Messages) != 0 || reply.Outcome != agent.OutcomeTool {
		t.Fatalf("called %q, reply %+v", kit.called, reply)
	}
	if call, ok := agent.TextualCall("  look_at_image: {\"image\":\"123\"}\n"); !ok || call.Name != "look_at_image" || call.Input == "" {
		t.Errorf("textual call not recognised: %+v %v", call, ok)
	}
	if _, ok := agent.TextualCall("sure, one sec"); ok {
		t.Error("an ordinary answer was taken for a tool call")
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
