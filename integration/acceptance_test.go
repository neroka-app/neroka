//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/agent"
)

// wishes are the ten of the acceptance: different places, no two alike.
var wishes = []string{
	"neroka, take a picture of yourself on a rooftop at golden hour",
	"send me a selfie in a mirror, casual",
	"take a picture of yourself by the sea, windy",
	"show me a picture of you with a coffee on a rainy street",
	"take a picture of yourself laughing at something on your phone",
	"a picture of you in a cosy café by the window",
	"snap a photo of yourself walking through a night market",
	"take a picture of you reading in bed, morning light",
	"send a pic of you on a balcony with city lights behind you",
	"take a picture of yourself in an elevator mirror, on the way up",
}

// TestTenPictureWishes is the acceptance of the picture flow: ten wishes,
// at once, each in a channel of its own, each answered with a picture or
// with one plain line that says why not, and no tool call rendered as text
// in any of the channels. The delivered pictures are logged with the
// request ids of the provider's calls. It runs when
// NEROKA_INTEGRATION_WISH_CHANNELS and NEROKA_INTEGRATION_WISH_WEBHOOKS
// name one channel and one webhook per wish, all served by the instance.
func TestTenPictureWishes(t *testing.T) {
	channels := strings.Split(os.Getenv("NEROKA_INTEGRATION_WISH_CHANNELS"), ",")
	webhooks := strings.Split(os.Getenv("NEROKA_INTEGRATION_WISH_WEBHOOKS"), ",")
	if len(channels) != len(wishes) || len(webhooks) != len(wishes) || channels[0] == "" {
		t.Skipf("NEROKA_INTEGRATION_WISH_CHANNELS and NEROKA_INTEGRATION_WISH_WEBHOOKS do not name %d channels", len(wishes))
	}
	requireEnv(t)
	clients := make([]*client, len(wishes))
	for i := range wishes {
		clients[i] = newClientIn(t, channels[i], webhooks[i])
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		pictures int
	)
	for i, text := range wishes {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			c := clients[i]
			started := time.Now()
			probeID, err := c.postWebhook(ctx, text)
			if err != nil {
				t.Errorf("wish %d: post: %v", i+1, err)
				return
			}
			ack, err := waitReply(ctx, c, probeID, 0, 2*time.Minute)
			if err != nil {
				t.Errorf("wish %d: %v", i+1, err)
				return
			}
			t.Logf("wish %d (%s): %q | acknowledgement after %s: %q", i+1, channels[i], text, time.Since(started).Round(time.Millisecond), oneLine(ack.Content))
			result, err := waitReply(ctx, c, probeID, 1, 13*time.Minute)
			if err != nil {
				t.Errorf("wish %d: %v", i+1, err)
				return
			}
			mu.Lock()
			if len(result.Attachments) > 0 {
				pictures++
			}
			mu.Unlock()
			t.Logf("wish %d: after %s %s", i+1, time.Since(started).Round(time.Second), outcomeOf(result))
			if len(result.Attachments) == 0 && (strings.Contains(result.Content, "\n") || !lower(result.Content)) {
				t.Errorf("wish %d: the reason is not one plain line: %q", i+1, result.Content)
			}
			for _, m := range []message{ack, result} {
				assertChannelSafe(t, m.Content)
				if agent.LooksLikeToolCall(m.Content) {
					t.Errorf("wish %d: a tool call rendered as text reached the channel: %q", i+1, m.Content)
				}
			}
		})
	}
	wg.Wait()
	t.Logf("ten wishes answered: %d pictures, %d plain lines", pictures, len(wishes)-pictures)
	logImageCalls(t, pictures)
}

// waitReply returns the n-th message of the bot after the probe, oldest
// first, or gives up after the limit.
func waitReply(ctx context.Context, c *client, probeID string, n int, limit time.Duration) (message, error) {
	started := time.Now()
	since := mustID(probeID)
	for {
		found, err := readChannel(ctx, c, since)
		if err != nil {
			return message{}, fmt.Errorf("read the channel: %w", err)
		}
		if len(found) > n {
			return found[n], nil
		}
		if time.Since(started) > limit {
			return message{}, fmt.Errorf("no %d. message within %s; messages so far: %d", n+1, limit, len(found))
		}
		time.Sleep(3 * time.Second)
	}
}

// outcomeOf describes the follow-up of a wish for the log.
func outcomeOf(m message) string {
	if len(m.Attachments) == 0 {
		return "the line " + oneLine(m.Content)
	}
	names := make([]string, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		names = append(names, a.Filename)
	}
	return "the picture " + strings.Join(names, ", ")
}

// logImageCalls lists the image tool calls of the service log with their
// request ids, and fails when the log does not account for every wish and
// every delivered picture.
func logImageCalls(t *testing.T, pictures int) {
	t.Helper()
	path, cmd := os.Getenv("NEROKA_INTEGRATION_LOG_FILE"), os.Getenv("NEROKA_INTEGRATION_LOG_CMD")
	if path == "" && cmd == "" {
		t.Log("no service log: the provider's calls are not listed")
		return
	}
	var lines []string
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		data, err := readLog(path, cmd)
		if err != nil {
			t.Fatalf("service log: %v", err)
		}
		lines = nil
		for line := range strings.SplitSeq(string(data), "\n") {
			if strings.Contains(line, `"msg":"image tool"`) && strings.Contains(line, `"tool":"take_a_picture"`) {
				lines = append(lines, line)
			}
		}
		if len(lines) >= len(wishes) {
			break
		}
	}
	withIDs := 0
	for _, line := range lines {
		if strings.Contains(line, `"ok":true`) && strings.Contains(line, `"request_ids":"`) && !strings.Contains(line, `"request_ids":""`) {
			withIDs++
		}
		if start := strings.Index(line, "{"); start >= 0 {
			t.Log(line[start:])
		}
	}
	if len(lines) != len(wishes) {
		t.Errorf("%d image tool calls in the service log for %d wishes: the log does not account for every wish", len(lines), len(wishes))
	}
	if pictures != withIDs {
		t.Errorf("%d pictures delivered, %d logged with a request id", pictures, withIDs)
	}
}
