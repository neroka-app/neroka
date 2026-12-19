//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ask posts one message and returns the bot's answer, lowercase, all parts joined.
func ask(ctx context.Context, t *testing.T, c *client, mark, text string) string {
	t.Helper()
	return askWithin(ctx, t, c, mark, text, 60*time.Second)
}

// askWithin is ask with a bounded wait for the answer.
func askWithin(ctx context.Context, t *testing.T, c *client, mark, text string, wait time.Duration) string {
	t.Helper()
	probeID, err := c.postWebhook(ctx, text+" "+mark)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	replies, err := c.repliesWithin(ctx, probeID, wait)
	if err != nil {
		t.Fatalf("%s (message %s): %v", mark, probeID, err)
	}
	parts := make([]string, 0, len(replies))
	for _, m := range replies {
		assertChannelSafe(t, m.Content)
		parts = append(parts, m.Content)
		t.Logf("probe=%s message_id=%s reply_message_id=%s content=%q", mark, probeID, m.ID, m.Content)
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

// conversation is a three-turn exchange whose third message refers back to the
// first. restart runs between the second and the third message.
func conversation(t *testing.T, c *client, prefix string, restart func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	first := ask(ctx, t, c, prefix+"-1", "my favourite number is 17, remember that")
	if first == "" {
		t.Fatal("no answer to the first message")
	}
	ask(ctx, t, c, prefix+"-2", "and my favourite colour is teal")
	if restart != nil {
		restart()
	}
	third := ask(ctx, t, c, prefix+"-3", "what's my favourite number? just the number")
	if !strings.Contains(third, "17") {
		t.Errorf("third answer does not recall the first message: %q", third)
	}
}

// (a) small talk: no lookup. It runs first, in the empty channel of the
// run: with nothing to look up, the model has no reason to read. The
// per-turn log line says so when the service's log is available
// (NEROKA_INTEGRATION_LOG_FILE).
func TestContextSmallTalk(t *testing.T) {
	requireEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	mark := "nrk-" + commitOrLocal() + "-small"
	askAndCheckTool(ctx, t, contextClient(t), mark, "hey you, how's your night going", 0)
}

// (b) she knows the current conversation.
func TestContextThreeTurnConversation(t *testing.T) {
	requireEnv(t)
	conversation(t, contextClient(t), "nrk-"+commitOrLocal()+"-ctx", nil)
}

// (c) she still knows it after a restart: the window is read from Discord.
func TestContextAfterRestart(t *testing.T) {
	requireEnv(t)
	restartCmd, health := os.Getenv("NEROKA_INTEGRATION_RESTART_CMD"), os.Getenv("NEROKA_INTEGRATION_HEALTH")
	if restartCmd == "" || health == "" {
		t.Skip("NEROKA_INTEGRATION_RESTART_CMD and NEROKA_INTEGRATION_HEALTH are not set")
	}
	conversation(t, contextClient(t), "nrk-"+commitOrLocal()+"-restart", func() {
		parts := strings.Fields(restartCmd)
		out, err := exec.Command(parts[0], parts[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("restart: %v: %s", err, out)
		}
		deadline := time.Now().Add(60 * time.Second)
		for {
			var body struct {
				Gateway string `json:"gateway"`
			}
			if getHealth(health, &body) == nil && body.Gateway == "Ready" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the instance did not come back within 60 seconds")
			}
			time.Sleep(time.Second)
		}
	})
}

// smallTalk is what the lookup test fills a channel with: short lines that
// read like ordinary talk. None of them tells her what to say; her answer to
// each is whatever it is. What matters is the distance: one exchange per
// line, each answered before the next is posted.
var smallTalk = []string{
	"the metro was late again this morning",
	"it's freezing here today",
	"i finally fixed the kitchen tap",
	"found an old mixtape from 2009",
	"the neighbour's dog barked all night",
	"made soup, nothing fancy",
	"my keyboard's space bar is dying",
	"saw a fox on my run",
	"the sky's that flat grey again",
	"deadline moved to friday",
	"i keep losing the same pen",
	"the bakery on the corner closed",
	"rearranged my desk, it looks worse",
	"someone's car alarm has been going for an hour",
	"i need a new pair of shoes",
	"the laundry machine ate a sock",
	"tried a new coffee, too bitter",
	"the lamp in the hall flickers",
	"my back hates this chair",
	"it rained for five minutes and stopped",
	"i've been reading the same page for an hour",
	"the elevator's broken again",
	"my phone's at four percent",
	"i burned the toast twice today",
	"there's a cat that sits on my window sill",
	"i forgot my umbrella, of course",
	"the bus driver sang along to the radio",
	"my plant is finally growing",
}

// (d) something further back than the window: the channel tool is used. The
// code word sits a known distance beyond the window (one exchange per line,
// each answered before the next is posted) and within one tool call's reach.
func TestContextLookupBeyondTheWindow(t *testing.T) {
	requireEnv(t)
	c := contextClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	mark := "nrk-" + commitOrLocal() + "-lookup"
	ask(ctx, t, c, mark+"-fact", "the code word is pinecone, keep it in mind")
	for i := range windowSize() + 4 {
		ask(ctx, t, c, fmt.Sprintf("%s-f%d", mark, i), smallTalk[i%len(smallTalk)])
	}
	probeID, err := c.postWebhook(ctx, "what was the code word i gave you earlier in this channel? just the word "+mark+"-ask")
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	replies, err := c.repliesWithin(ctx, probeID, 120*time.Second)
	if err != nil {
		t.Fatalf("%s-ask (message %s): %v", mark, probeID, err)
	}
	parts := make([]string, 0, len(replies))
	for _, m := range replies {
		assertChannelSafe(t, m.Content)
		parts = append(parts, m.Content)
		t.Logf("probe=%s-ask message_id=%s reply_message_id=%s content=%q", mark, probeID, m.ID, m.Content)
	}
	answer := strings.ToLower(strings.Join(parts, "\n"))
	if !strings.Contains(answer, "pinecone") {
		t.Errorf("the answer does not contain the code word from beyond the window: %q", answer)
	}
	if calls := toolCallsFor(t, probeID); calls < 1 {
		t.Errorf("the channel tool was not used for a lookup beyond the window (tool_calls %d)", calls)
	}
}

// askAndCheckTool asks one message and asserts the number of tool calls of
// its turn in the service log.
func askAndCheckTool(ctx context.Context, t *testing.T, c *client, mark, text string, wantCalls int) {
	t.Helper()
	probeID, err := c.postWebhook(ctx, text+" "+mark)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	replies, err := c.repliesWithin(ctx, probeID, 60*time.Second)
	if err != nil {
		t.Fatalf("%s (message %s): %v", mark, probeID, err)
	}
	for _, m := range replies {
		assertChannelSafe(t, m.Content)
		t.Logf("probe=%s message_id=%s reply_message_id=%s content=%q", mark, probeID, m.ID, m.Content)
	}
	if calls := toolCallsFor(t, probeID); calls != wantCalls {
		t.Errorf("%s: tool_calls %d, want %d", mark, calls, wantCalls)
	}
}

// toolCallsFor reads tool_calls of the turn for a message id from the
// service log: a file (NEROKA_INTEGRATION_LOG_FILE) or a command that
// prints the log (NEROKA_INTEGRATION_LOG_CMD, for example "docker logs
// neroka"). Without either the check is skipped with a notice.
func toolCallsFor(t *testing.T, probeID string) int {
	t.Helper()
	path, cmd := os.Getenv("NEROKA_INTEGRATION_LOG_FILE"), os.Getenv("NEROKA_INTEGRATION_LOG_CMD")
	if path == "" && cmd == "" {
		t.Log("NEROKA_INTEGRATION_LOG_FILE or NEROKA_INTEGRATION_LOG_CMD is not set: tool use is not asserted")
		return 0
	}
	key := `"message_id":"` + probeID + `"`
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := readLog(path, cmd)
		if err == nil {
			for line := range strings.SplitSeq(string(data), "\n") {
				if !strings.Contains(line, key) || !strings.Contains(line, `"msg":"turn"`) {
					continue
				}
				var entry struct {
					ToolCalls int `json:"tool_calls"`
				}
				if json.Unmarshal([]byte(line), &entry) == nil {
					return entry.ToolCalls
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no turn log line for message %s in the service log (%v)", probeID, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func commitOrLocal() string {
	name := commit()
	if name == "" {
		return "local"
	}
	return name
}

// readLog returns the service log from a file or a command.
func readLog(path, cmd string) ([]byte, error) {
	if path != "" {
		return os.ReadFile(path)
	}
	parts := strings.Fields(cmd)
	out, err := exec.Command(parts[0], parts[1:]...).Output()
	return out, err
}

// windowSize is the instance's NEROKA_CONTEXT_MESSAGES.
func windowSize() int {
	n, err := strconv.Atoi(os.Getenv("NEROKA_INTEGRATION_CONTEXT_MESSAGES"))
	if err != nil || n < 1 {
		return 40
	}
	return n
}

func getHealth(url string, into any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(into)
	return errors.Join(decodeErr, resp.Body.Close())
}
