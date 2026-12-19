//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The picture flow. NEROKA_INTEGRATION_PICTURE says how far it goes: real
// orders one picture from the provider (pushes to main, one picture per
// pipeline run), dry stops at the spend cap set to zero (pull requests), so
// everything up to the provider call is exercised without a charge.
const wish = "neroka, take a picture of yourself on a rooftop at golden hour"

func TestPictureFlow(t *testing.T) {
	mode := os.Getenv("NEROKA_INTEGRATION_PICTURE")
	if mode == "" {
		t.Skip("NEROKA_INTEGRATION_PICTURE is not set")
	}
	requireEnv(t)
	// The flow runs in a fresh channel of its own, with a webhook of its own:
	// no history of earlier attempts, and no other instance answering there.
	oldChannel, oldWebhook := channelID, webhookURL
	defer func() { channelID, webhookURL = oldChannel, oldWebhook }()
	channelID, webhookURL = os.Getenv("NEROKA_INTEGRATION_PICTURE_CHANNEL_ID"), os.Getenv("NEROKA_INTEGRATION_PICTURE_WEBHOOK_URL")
	if channelID == "" || webhookURL == "" {
		t.Fatal("NEROKA_INTEGRATION_PICTURE_CHANNEL_ID and NEROKA_INTEGRATION_PICTURE_WEBHOOK_URL are not set")
	}
	c := newClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()

	// The first wish: the acknowledgement within seconds, then the picture
	// or the line with the reason.
	probeID, err := c.postWebhook(ctx, wish)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	// the first model call of the flow decides the acknowledgement; the
	// provider takes anything from a few seconds to half a minute
	ack, ackLatency := firstReply(ctx, t, c, probeID, 90*time.Second)
	t.Logf("acknowledgement after %s: %q", ackLatency, oneLine(ack.Content))
	if !lower(ack.Content) {
		t.Errorf("the acknowledgement is not lower case: %q", ack.Content)
	}
	wait, wantPicture := 9*time.Minute, true
	if mode != "real" {
		wait, wantPicture = 60*time.Second, false
	}
	result, deliveryLatency := pictureOrLine(ctx, t, c, probeID, wait, wantPicture)
	if wantPicture {
		t.Logf("picture after %s: %d attachment(s), %q", deliveryLatency, len(result.Attachments), oneLine(result.Content))
	} else {
		t.Logf("dry run after %s: %q", deliveryLatency, oneLine(result.Content))
		if !strings.Contains(result.Content, "cap") {
			t.Errorf("the dry run should end at the spend cap, got %q", result.Content)
		}
	}

	// The same wish again: no second picture.
	before := len(result.Attachments)
	secondID, err := c.postWebhook(ctx, wish)
	if err != nil {
		t.Fatalf("second probe: %v", err)
	}
	again, _ := firstReply(ctx, t, c, secondID, 90*time.Second)
	t.Logf("the same wish again, after a moment: %q", oneLine(again.Content))
	time.Sleep(10 * time.Second)
	all, err := readChannel(ctx, c, mustID(secondID))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if len(m.Attachments) > 0 {
			t.Errorf("a second picture was sent for the same wish (%d attachments before)", before)
		}
	}
	cost, calls := costOf(t)
	t.Logf("cost of the flow: %s", cost)
	if calls == 0 {
		t.Error("the service never ran an image tool; the messages seen came from another instance")
	}
}

// readChannel lists the bot's messages after an id, waiting out a rate
// limit: other runs share the channel's read budget.
func readChannel(ctx context.Context, c *client, since int64) ([]message, error) {
	var found []message
	var err error
	for range 6 {
		found, err = c.botMessagesSince(ctx, since)
		if err == nil || !strings.Contains(err.Error(), "429") {
			return found, err
		}
		time.Sleep(5 * time.Second)
	}
	return found, err
}

// firstReply waits for the first message of the bot after a probe and
// returns it with how long it took.
func firstReply(ctx context.Context, t *testing.T, c *client, probeID string, limit time.Duration) (message, time.Duration) {
	t.Helper()
	started := time.Now()
	since := mustID(probeID)
	for {
		found, err := readChannel(ctx, c, since)
		if err != nil {
			t.Fatalf("read the channel: %v", err)
		}
		if len(found) > 0 {
			return found[0], time.Since(started)
		}
		if time.Since(started) > limit {
			t.Fatalf("no answer within %s", limit)
		}
		time.Sleep(time.Second)
	}
}

// pictureOrLine waits for the follow-up of a picture tool: a message with
// an attachment when a picture is wanted, else the one line with the reason.
func pictureOrLine(ctx context.Context, t *testing.T, c *client, probeID string, limit time.Duration, picture bool) (message, time.Duration) {
	t.Helper()
	started := time.Now()
	since := mustID(probeID)
	for {
		found, err := readChannel(ctx, c, since)
		if err != nil {
			t.Fatalf("read the channel: %v", err)
		}
		for _, m := range found[1:] {
			if picture && len(m.Attachments) > 0 || !picture && m.Content != found[0].Content {
				return m, time.Since(started)
			}
		}
		if time.Since(started) > limit {
			t.Fatalf("no picture within %s; messages so far: %d", limit, len(found))
		}
		time.Sleep(3 * time.Second)
	}
}

// costOf sums what the service log says the image tools cost, and prints
// the lines, so the cost is visible in the run log.
func costOf(t *testing.T) (string, int) {
	t.Helper()
	cmd := os.Getenv("NEROKA_INTEGRATION_LOG_CMD")
	if cmd == "" {
		return "unknown: NEROKA_INTEGRATION_LOG_CMD is not set", 0
	}
	parts := strings.Fields(cmd)
	out, err := exec.Command(parts[0], parts[1:]...).Output()
	if err != nil {
		t.Logf("service log: %v", err)
	}
	total, count := 0.0, 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if !strings.Contains(line, `"msg":"image tool"`) {
			continue
		}
		count++
		t.Log("service: " + line)
		var entry struct {
			Cost float64 `json:"cost_usd"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil {
			total += entry.Cost
		}
	}
	return fmt.Sprintf("$%.4f over %d image tool calls", total, count), count
}

func mustID(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func oneLine(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	if len(first) > 120 {
		first = first[:120]
	}
	return first
}

func lower(text string) bool { return bytes.Equal([]byte(text), []byte(strings.ToLower(text))) }
