package nanogpt_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

const key = "test-key"

var ask = nanogpt.ChatRequest{
	Model:       "describer",
	Messages:    []nanogpt.Message{nanogpt.Text("user", "hi")},
	MaxTokens:   10,
	Temperature: 0.7,
}

func client(t *testing.T, f *tooltest.Fake) *nanogpt.Client {
	t.Helper()
	c := nanogpt.New(f.URL+"/", key)
	c.SetBackoff(0)
	return c
}

func TestChatRetriesAndReasonCodes(t *testing.T) {
	fine := tooltest.ChatStep{Content: "fine"}
	tests := []struct {
		name   string
		steps  []tooltest.ChatStep
		want   string
		reason nanogpt.Reason
		status int
		calls  int
	}{
		{name: "first try", steps: []tooltest.ChatStep{fine}, want: "fine", calls: 1},
		{name: "429 then fine", steps: []tooltest.ChatStep{{Status: http.StatusTooManyRequests, Body: `{"error":{"message":"slow down"}}`}, fine}, want: "fine", calls: 2},
		{name: "5xx twice then fine", steps: []tooltest.ChatStep{{Status: 500, Body: `{"error":{"message":"upstream"}}`}, {Status: http.StatusBadGateway, Body: `bad gateway`}, fine}, want: "fine", calls: 3},
		{name: "5xx three times", steps: []tooltest.ChatStep{{Status: http.StatusServiceUnavailable, Body: `{"error":{"message":"queue full"}}`}, {Status: 500, Body: `{"error":{"message":"again"}}`}, {Status: http.StatusBadGateway, Body: `{"error":{"message":"gateway"}}`}}, reason: nanogpt.ReasonHTTPStatus, status: 502, calls: 3},
		{name: "429 three times", steps: []tooltest.ChatStep{{Status: http.StatusTooManyRequests, Body: `{"error":{"message":"slow"}}`}, {Status: http.StatusTooManyRequests, Body: `{"error":{"message":"down"}}`}, {Status: http.StatusTooManyRequests, Body: `{"error":{"message":"again"}}`}}, reason: nanogpt.ReasonRateLimited, status: 429, calls: 3},
		{name: "content filter 400", steps: []tooltest.ChatStep{{Status: 400, Body: `{"error":{"message":"flagged by the content filter","type":"invalid_request_error","code":"content_policy_violation"}}`}}, reason: nanogpt.ReasonRefused, status: 400, calls: 1},
		{name: "safety code 403", steps: []tooltest.ChatStep{{Status: http.StatusForbidden, Body: `{"error":{"code":"sensitive_content_detected","message":"no"}}`}}, reason: nanogpt.ReasonRefused, status: 403, calls: 1},
		{name: "other 400", steps: []tooltest.ChatStep{{Status: 400, Body: `{"error":{"message":"prompt is required","code":"missing_prompt"}}`}}, reason: nanogpt.ReasonHTTPStatus, status: 400, calls: 1},
		{name: "401 is not retried", steps: []tooltest.ChatStep{{Status: http.StatusUnauthorized, Body: `{"error":{"message":"bad key","code":"invalid_api_key"}}`}}, reason: nanogpt.ReasonHTTPStatus, status: 401, calls: 1},
		{name: "finish reason content filter", steps: []tooltest.ChatStep{{Finish: "content_filter"}}, reason: nanogpt.ReasonRefused, calls: 1},
		{name: "error object in a 200", steps: []tooltest.ChatStep{{Body: `{"error":{"message":"unsafe image","code":"moderation"}}`}}, reason: nanogpt.ReasonRefused, calls: 1},
		{name: "no choices", steps: []tooltest.ChatStep{{Body: `{"choices":[]}`}}, reason: nanogpt.ReasonInvalidResponse, calls: 1},
		{name: "not json", steps: []tooltest.ChatStep{{Body: "<html>oops</html>"}}, reason: nanogpt.ReasonInvalidResponse, calls: 1},
		{name: "cut off", steps: []tooltest.ChatStep{{Finish: "length"}}, reason: nanogpt.ReasonInvalidResponse, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tooltest.New(t, tt.steps, nil)
			res, err := client(t, f).Chat(context.Background(), ask)
			if tt.reason == "" {
				if err != nil || res.Content != tt.want {
					t.Fatalf("content %q, err %v; want %q, no error", res.Content, err, tt.want)
				}
			} else {
				checkFailure(t, err, tt.reason, tt.status, tt.calls)
			}
			if f.Chats() != tt.calls {
				t.Errorf("%d requests, want %d", f.Chats(), tt.calls)
			}
			checkAuth(t, f)
		})
	}
}

// checkFailure asserts that err is a provider error with the given reason,
// status and number of attempts, and that the provider's message survived.
func checkFailure(t *testing.T, err error, reason nanogpt.Reason, status, calls int) {
	t.Helper()
	failed, ok := errors.AsType[*nanogpt.Error](err)
	if !ok {
		t.Fatalf("err %v, want a *nanogpt.Error", err)
	}
	if failed.Reason != reason || failed.Status != status || failed.Attempts != calls {
		t.Fatalf("got reason %s status %d attempts %d; want %s %d %d", failed.Reason, failed.Status, failed.Attempts, reason, status, calls)
	}
	if status != 0 && failed.Message == "" {
		t.Fatal("the provider's message was dropped")
	}
}

// checkAuth asserts that every request carried the bearer key.
func checkAuth(t *testing.T, f *tooltest.Fake) {
	t.Helper()
	for _, auth := range f.Auth() {
		if auth != "Bearer "+key {
			t.Errorf("authorization %q, want the bearer key", auth)
		}
	}
}

func TestChatDeadlineIsNotRetried(t *testing.T) {
	f := tooltest.New(t, []tooltest.ChatStep{{Content: "late", Delay: 150 * time.Millisecond}}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := client(t, f).Chat(ctx, ask)
	failed, ok := errors.AsType[*nanogpt.Error](err)
	if !ok || failed.Reason != nanogpt.ReasonTimeout || failed.Attempts != 1 || f.Chats() != 1 {
		t.Fatalf("err %v, requests %d; want one attempt ending in timeout", err, f.Chats())
	}
}

func TestChatCallerCancel(t *testing.T) {
	f := tooltest.New(t, []tooltest.ChatStep{{Content: "late", Delay: 150 * time.Millisecond}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := client(t, f).Chat(ctx, ask)
	if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != nanogpt.ReasonCanceled {
		t.Fatalf("err %v, want canceled", err)
	}
}

func TestUnreachableIsRetried(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	url := f.URL
	f.Close()
	_, err := nanogpt.New(url, key).Chat(context.Background(), ask)
	failed, ok := errors.AsType[*nanogpt.Error](err)
	if !ok || failed.Reason != nanogpt.ReasonUnreachable || failed.Attempts != nanogpt.Attempts {
		t.Fatalf("err %v, want unreachable after %d attempts", err, nanogpt.Attempts)
	}
}

func TestChatCapturesUsageCostAndRequest(t *testing.T) {
	tests := []struct {
		name      string
		cost      string
		wantCost  float64
		wantKnown bool
	}{
		{name: "number", cost: "0.0012", wantCost: 0.0012, wantKnown: true},
		{name: "numeric string", cost: `"0.5"`, wantCost: 0.5, wantKnown: true},
		{name: "absent", cost: "", wantKnown: false},
		{name: "malformed", cost: `"free"`, wantKnown: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tooltest.New(t, []tooltest.ChatStep{{Content: "seen", Cost: tt.cost, Tokens: 10, Reasoning: "because"}}, nil)
			res, err := client(t, f).Chat(context.Background(), nanogpt.ChatRequest{
				Model: "describer",
				Messages: []nanogpt.Message{
					nanogpt.Text("system", "rules"),
					nanogpt.WithImages("user", "what is this?", "data:image/png;base64,AAA"),
				},
				MaxTokens:       99,
				Temperature:     0.3,
				ReasoningEffort: "max",
			})
			if err != nil {
				t.Fatalf("chat: %v", err)
			}
			if res.Usage.PromptTokens != 10 || res.Usage.CompletionTokens != 10 || res.Usage.TotalTokens != 20 {
				t.Errorf("usage %+v, want 10/10/20 tokens", res.Usage)
			}
			if res.Usage.CostUSD != tt.wantCost || res.Usage.CostKnown != tt.wantKnown {
				t.Errorf("cost %v known %v, want %v %v", res.Usage.CostUSD, res.Usage.CostKnown, tt.wantCost, tt.wantKnown)
			}
			if res.Reasoning != "because" || res.RequestID != "chatcmpl-fake" || res.FinishReason != "stop" {
				t.Errorf("reasoning %q request %q finish %q", res.Reasoning, res.RequestID, res.FinishReason)
			}
			req := f.ChatRequests()[0]
			if req.Model != "describer" || req.MaxTokens != 99 || req.Temperature != 0.3 || req.ReasoningEffort != "max" || !req.IncludeUsage {
				t.Errorf("request %+v", req)
			}
			if req.Messages[0].Text() != "rules" || req.Messages[1].Text() != "what is this?" {
				t.Errorf("messages %+v", req.Messages)
			}
			if got := req.Messages[1].Images(); !slices.Equal(got, []string{"data:image/png;base64,AAA"}) {
				t.Errorf("image parts %v", got)
			}
		})
	}
}

func TestImageRequestAndAnswer(t *testing.T) {
	pic := tooltest.JPEG(3, 3)
	f := tooltest.New(t, nil, []tooltest.ImageStep{{Images: [][]byte{pic, pic}, Cost: "0.09", RequestID: "req-1"}})
	res, err := client(t, f).Image(context.Background(), nanogpt.ImageRequest{
		Model:      "image-model",
		Prompt:     "a photo",
		Resolution: "3:4",
		N:          1,
		Explicit:   true,
		References: []string{"data:image/jpeg;base64,AAA"},
	})
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	if len(res.Images) != 2 || !bytes.Equal(res.Images[0], pic) || !bytes.Equal(res.Images[1], pic) {
		t.Fatalf("images %d, want the two pictures sent", len(res.Images))
	}
	if res.CostUSD != 0.09 || !res.CostKnown || res.RequestID != "req-1" {
		t.Errorf("cost %v known %v request %q", res.CostUSD, res.CostKnown, res.RequestID)
	}
	req := f.ImageRequests()[0]
	if req.Model != "image-model" || req.Prompt != "a photo" || req.Resolution != "3:4" || req.N != 1 || !req.Explicit {
		t.Errorf("request %+v", req)
	}
	if got := req.ReferenceURLs(); !slices.Equal(got, []string{"data:image/jpeg;base64,AAA"}) {
		t.Errorf("references %v", got)
	}
	if auth := f.Auth(); !slices.Equal(auth, []string{"Bearer " + key}) {
		t.Errorf("authorization %v", auth)
	}
}

func TestImageReasonCodes(t *testing.T) {
	pic := tooltest.JPEG(3, 3)
	fine := tooltest.ImageStep{Images: [][]byte{pic}, Cost: "0.09"}
	tests := []struct {
		name   string
		steps  []tooltest.ImageStep
		reason nanogpt.Reason
		calls  int
	}{
		{name: "503 then fine", steps: []tooltest.ImageStep{{Status: http.StatusServiceUnavailable}, fine}, calls: 2},
		{name: "content policy 400", steps: []tooltest.ImageStep{{Status: 400, Body: `{"error":{"message":"prompt violates the content policy","code":"content_policy"}}`}}, reason: nanogpt.ReasonRefused, calls: 1},
		{name: "no image", steps: []tooltest.ImageStep{{Body: `{"data":[]}`}}, reason: nanogpt.ReasonInvalidResponse, calls: 1},
		{name: "bad base64", steps: []tooltest.ImageStep{{Body: `{"data":[{"b64_json":"!!!!"}]}`}}, reason: nanogpt.ReasonInvalidResponse, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tooltest.New(t, nil, tt.steps)
			_, err := client(t, f).Image(context.Background(), nanogpt.ImageRequest{Model: "m", Prompt: "p", N: 1, Explicit: true})
			if tt.reason == "" {
				if err != nil {
					t.Fatalf("image: %v", err)
				}
			} else if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != tt.reason {
				t.Fatalf("err %v, want %s", err, tt.reason)
			}
			if f.ImageCalls() != tt.calls {
				t.Errorf("%d image requests, want %d", f.ImageCalls(), tt.calls)
			}
		})
	}
}

func TestImageRequestIDFromHeader(t *testing.T) {
	f := tooltest.New(t, nil, []tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(2, 2)}}})
	res, err := client(t, f).Image(context.Background(), nanogpt.ImageRequest{Model: "m", Prompt: "p", N: 1})
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	if res.RequestID != "hdr-image-1" || res.CostKnown {
		t.Errorf("request %q cost known %v; want the header id and no cost", res.RequestID, res.CostKnown)
	}
}

// The provider refuses a model by location now and then: one call is
// refused, the next is served. Such a refusal is tried again.
func TestImageRetriesARegionRefusal(t *testing.T) {
	blocked := tooltest.ImageStep{Status: http.StatusForbidden,
		Body: `{"error":{"code":"model_unavailable_in_country","type":"region_blocked","message":"This model isn't available in your location."}}`}
	f := tooltest.New(t, nil, []tooltest.ImageStep{blocked, blocked, {Images: [][]byte{tooltest.JPEG(4, 4)}, RequestID: "img-9"}})
	c := client(t, f)
	c.SetBackoff(time.Millisecond)
	c.SetRegionBackoff(time.Millisecond)
	if _, err := c.Image(context.Background(), nanogpt.ImageRequest{Model: "m", Prompt: "p", N: 1}); err != nil || f.ImageCalls() != 3 {
		t.Fatalf("err %v after %d calls; want the picture on the third try", err, f.ImageCalls())
	}
}

// A region refusal that stays is a refusal with the provider's words and
// the id of its last call; a content filter is never tried again.
func TestImageRegionRefusalThatStaysIsARefusal(t *testing.T) {
	region := tooltest.ImageStep{Status: http.StatusServiceUnavailable, Body: `{"error":{"message":"Service is not available in your region"}}`}
	f := tooltest.New(t, nil, []tooltest.ImageStep{region, region, region})
	c := client(t, f)
	c.SetBackoff(time.Millisecond)
	c.SetRegionBackoff(time.Millisecond)
	_, err := c.Image(context.Background(), nanogpt.ImageRequest{Model: "m", Prompt: "p", N: 1})
	failed, ok := errors.AsType[*nanogpt.Error](err)
	if !ok || failed.Reason != nanogpt.ReasonRefused || !failed.Region || failed.Attempts != 3 || !strings.Contains(failed.Plain(), "not available in your region") || failed.RequestID == "" {
		t.Fatalf("region refusal: %v", err)
	}
	filter := tooltest.ImageStep{Status: http.StatusBadRequest, Body: `{"error":{"code":"content_filter","message":"blocked by the content filter"}}`}
	f = tooltest.New(t, nil, []tooltest.ImageStep{filter, filter, filter})
	if _, err = client(t, f).Image(context.Background(), nanogpt.ImageRequest{Model: "m", Prompt: "p", N: 1}); f.ImageCalls() != 1 {
		t.Fatalf("a content filter was tried again: %v, %d calls", err, f.ImageCalls())
	}
}

func TestImageParameters(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	f.SetModels(map[string]tooltest.ModelParameters{"v5.5": {Resolutions: []string{"1k", "2k"}, AspectRatios: []string{"3:4"}}})
	params, err := client(t, f).ImageParameters(context.Background(), "v5.5")
	if err != nil || !slices.Equal(params.Resolutions, []string{"1k", "2k"}) || !slices.Equal(params.AspectRatios, []string{"3:4"}) {
		t.Fatalf("parameters %+v, err %v", params, err)
	}
	if slices.Contains(f.Auth(), "Bearer "+key) {
		t.Error("the key was sent to a public route")
	}
	_, err = client(t, f).ImageParameters(context.Background(), "gone")
	if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != nanogpt.ReasonHTTPStatus || failed.Status != http.StatusNotFound || failed.Attempts != 1 {
		t.Fatalf("unknown model: %v, want one attempt ending in http_status 404", err)
	}
}

func TestChatNamesACutOffAnswer(t *testing.T) {
	f := tooltest.New(t, []tooltest.ChatStep{{Content: "partial answer", Finish: "length"}}, nil)
	res, err := client(t, f).Chat(context.Background(), ask)
	if err != nil || res.Content != "partial answer" || !res.Truncated {
		t.Fatalf("content %q truncated %v err %v; want the partial answer, marked truncated", res.Content, res.Truncated, err)
	}
}
