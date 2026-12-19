//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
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
	c := newClientIn(t, os.Getenv("NEROKA_INTEGRATION_PICTURE_CHANNEL_ID"), os.Getenv("NEROKA_INTEGRATION_PICTURE_WEBHOOK_URL"))
	// a picture with two regenerations took nine minutes on the provider in
	// the pipeline
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()

	// The first wish: the acknowledgement within seconds, then the picture
	// or the line with the reason.
	started := time.Now()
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
	wait, wantPicture := 13*time.Minute, true
	if mode != "real" {
		wait, wantPicture = 60*time.Second, false
	}
	var result message
	var deliveryLatency time.Duration
	if wantPicture {
		// a picture, or one plain line with the reason: the provider's image
		// may fail the check against her face three times, or the provider
		// may refuse. The flow is whole when the line says why.
		followed, readErr := waitReply(ctx, c, probeID, 1, wait)
		if readErr != nil {
			t.Fatalf("after the acknowledgement: %v", readErr)
		}
		result, deliveryLatency = followed, time.Since(started)
		t.Logf("%s after %s: %d attachment(s), %q", outcomeOf(result), deliveryLatency, len(result.Attachments), oneLine(result.Content))
		if len(result.Attachments) == 0 {
			for _, code := range pictureFailureCodes(t) {
				if !slices.Contains(providerReasons, code) {
					t.Errorf("no picture, and for a reason that is the service's: %s", code)
				}
			}
		}
	} else {
		result, deliveryLatency = pictureOrLine(ctx, t, c, probeID, wait, false)
		t.Logf("dry run after %s: %q", deliveryLatency, oneLine(result.Content))
		if !strings.Contains(result.Content, "cap") {
			t.Errorf("the dry run should end at the spend cap, got %q", result.Content)
		}
	}

	// The same wish again: no second picture.
	if len(result.Attachments) > 0 {
		secondID, postErr := c.postWebhook(ctx, wish)
		if postErr != nil {
			t.Fatalf("second probe: %v", postErr)
		}
		again, _ := firstReply(ctx, t, c, secondID, 90*time.Second)
		t.Logf("the same wish again, after a moment: %q", oneLine(again.Content))
		time.Sleep(10 * time.Second)
		all, listErr := readChannel(ctx, c, mustID(secondID))
		if listErr != nil {
			t.Fatal(listErr)
		}
		for _, m := range all {
			if len(m.Attachments) > 0 {
				t.Error("a second picture was sent for the same wish")
			}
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

// providerReasons are why a picture may fail with the service in order: the
// provider's image did not pass the check against her face three times, the
// check read it as minor-coded, or the provider refused.
var providerReasons = []string{"identity_mismatch", "minor_coded", "refused_by_provider"}

// pictureFailureCodes lists the reason codes of the picture calls that
// failed, from the service log.
func pictureFailureCodes(t *testing.T) []string {
	t.Helper()
	path, cmd := os.Getenv("NEROKA_INTEGRATION_LOG_FILE"), os.Getenv("NEROKA_INTEGRATION_LOG_CMD")
	if path == "" && cmd == "" {
		return nil
	}
	data, err := readLog(path, cmd)
	if err != nil {
		t.Fatalf("service log: %v", err)
	}
	var codes []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.Contains(line, `"msg":"image tool"`) || !strings.Contains(line, `"tool":"take_a_picture"`) || strings.Contains(line, `"ok":true`) {
			continue
		}
		var entry struct {
			Code string `json:"reason_code"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Code != "" {
			codes = append(codes, entry.Code)
		}
	}
	return codes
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
