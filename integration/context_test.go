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
	probeID, err := c.postWebhook(ctx, text+" "+mark)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	replies, err := c.replies(ctx, probeID)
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

// (a) she knows the current conversation.
func TestContextThreeTurnConversation(t *testing.T) {
	requireEnv(t)
	conversation(t, newClient(t), "nrk-"+commitOrLocal()+"-ctx", nil)
}

// (b) she still knows it after a restart: the window is read from Discord.
func TestContextAfterRestart(t *testing.T) {
	requireEnv(t)
	restartCmd, health := os.Getenv("NEROKA_INTEGRATION_RESTART_CMD"), os.Getenv("NEROKA_INTEGRATION_HEALTH")
	if restartCmd == "" || health == "" {
		t.Skip("NEROKA_INTEGRATION_RESTART_CMD and NEROKA_INTEGRATION_HEALTH are not set")
	}
	conversation(t, newClient(t), "nrk-"+commitOrLocal()+"-restart", func() {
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

// (c) something further back than the window: the channel tool is used.
func TestContextLookupBeyondTheWindow(t *testing.T) {
	requireEnv(t)
	c := newClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	mark := "nrk-" + commitOrLocal() + "-lookup"
	if ask(ctx, t, c, mark+"-fact", "the code word is pinecone, keep it in mind") == "" {
		t.Fatal("no answer to the code word message")
	}
	// more messages than the window holds, so the code word is out of sight;
	// each filler is answered before the next one is posted (turns of a
	// channel run one at a time)
	for i := range windowSize() + 4 {
		ask(ctx, t, c, fmt.Sprintf("%s-f%d", mark, i), fmt.Sprintf("filler %d, just say ok", i))
	}
	answer := ask(ctx, t, c, mark+"-ask", "what was the code word i gave you? just the word")
	if !strings.Contains(answer, "pinecone") {
		t.Errorf("the answer does not contain the code word from beyond the window: %q", answer)
	}
}

// (d) small talk; the per-turn log line shows whether the tool was used.
func TestContextSmallTalk(t *testing.T) {
	requireEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if answer := ask(ctx, t, newClient(t), "nrk-"+commitOrLocal()+"-small", "hey you, how's your night going"); answer == "" {
		t.Fatal("no answer")
	}
}

// windowSize is the instance's NEROKA_CONTEXT_MESSAGES.
func windowSize() int {
	n, err := strconv.Atoi(os.Getenv("NEROKA_INTEGRATION_CONTEXT_MESSAGES"))
	if err != nil || n < 1 {
		return 40
	}
	return n
}

func commitOrLocal() string {
	name := commit()
	if name == "" {
		return "local"
	}
	return name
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
