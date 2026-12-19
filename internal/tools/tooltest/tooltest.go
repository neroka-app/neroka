// Package tooltest holds the fakes of the image tools' tests: a fake of the
// two NanoGPT endpoints, tiny generated images and a minimal asset tree.
package tooltest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/tools"
)

// JPEG returns a tiny generated JPEG of the given size.
func JPEG(width, height int) []byte {
	return encode(width, height, color.Gray{Y: 128}, func(w io.Writer, img image.Image) error {
		return jpeg.Encode(w, img, nil)
	})
}

// PNG returns a tiny generated PNG of the given size.
func PNG(width, height int) []byte {
	return encode(width, height, color.Gray{Y: 200}, png.Encode)
}

type encoder func(w io.Writer, img image.Image) error

func encode(width, height int, c color.Color, save encoder) []byte {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			if (x+y)%2 == 0 {
				img.Set(x, y, c)
			}
		}
	}
	var buf bytes.Buffer
	if err := save(&buf, img); err != nil {
		panic("tooltest: encode image: " + err.Error())
	}
	return buf.Bytes()
}

// ChatStep is one canned answer of the chat endpoint.
type ChatStep struct {
	Content   string // the assistant message
	Reasoning string
	Finish    string // finish_reason; "stop" when empty
	Status    int    // 0 or 200: success; anything else is an error answer
	Body      string // the raw body, instead of the built one
	Cost      string // usage.cost, as the provider writes it
	Tokens    int    // prompt, completion and total tokens at once
	Delay     time.Duration
}

// ImageStep is one canned answer of the image endpoint.
type ImageStep struct {
	Images    [][]byte // the pictures, sent as b64_json
	Cost      string   // cost, as the provider writes it
	RequestID string
	Status    int
	Body      string // the raw error body when Status is not a success
	Delay     time.Duration
}

// ModelParameters is the size metadata of an image model in a fake: what
// the real /api/v1/images/models/<id>/endpoints route lists.
type ModelParameters struct {
	Resolutions  []string `json:"resolutions"`
	AspectRatios []string `json:"aspect_ratio,omitempty"`
}

// Fake imitates the two NanoGPT endpoints. The n-th chat request is answered
// with the n-th ChatStep, the n-th image request with the n-th ImageStep; a
// request without a step gets a 500. Every answer carries an
// X-Request-ID header. The public model metadata route answers for the
// models given to SetModels and 404 for any other.
type Fake struct {
	*httptest.Server
	Chat   []ChatStep
	Images []ImageStep

	mu        sync.Mutex
	chats     int
	images    int
	metas     int
	auth      []string
	models    map[string]ModelParameters
	chatReqs  []ChatRequest
	imageReqs []ImageRequest
}

// New starts a fake; it is closed when the test ends.
func New(t *testing.T, chat []ChatStep, images []ImageStep) *Fake {
	t.Helper()
	f := &Fake{Chat: chat, Images: images}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			t.Errorf("tooltest: read request body: %v", readErr)
		}
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/endpoints") {
			f.metadata(t, w, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/images/models/"), "/endpoints"))
			return
		}
		switch r.URL.Path {
		case "/api/v1/chat/completions":
			f.mu.Lock()
			f.chatReqs = append(f.chatReqs, decode(t, body, ChatRequest{}))
			step := ChatStep{Status: http.StatusInternalServerError}
			if f.chats < len(f.Chat) {
				step = f.Chat[f.chats]
			}
			f.chats++
			f.mu.Unlock()
			time.Sleep(step.Delay)
			w.Header().Set("X-Request-ID", fmt.Sprintf("hdr-chat-%d", f.Chats()))
			answer(t, w, step.Status, step.Body, chatBody(step))
		case "/api/v1/images":
			f.mu.Lock()
			f.imageReqs = append(f.imageReqs, decode(t, body, ImageRequest{}))
			step := ImageStep{Status: http.StatusInternalServerError}
			if f.images < len(f.Images) {
				step = f.Images[f.images]
			}
			f.images++
			f.mu.Unlock()
			time.Sleep(step.Delay)
			w.Header().Set("X-Request-ID", fmt.Sprintf("hdr-image-%d", f.ImageCalls()))
			answer(t, w, step.Status, step.Body, imageBody(step))
		default:
			t.Errorf("tooltest: unexpected path %s", r.URL.Path)
			http.Error(w, "unexpected", 599)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// SetModels declares the size metadata of image models.
func (f *Fake) SetModels(models map[string]ModelParameters) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.models = models
}

// Metadata returns how many model metadata requests arrived.
func (f *Fake) Metadata() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.metas
}

// metadata answers the public route that lists what a model takes for size.
func (f *Fake) metadata(t *testing.T, w http.ResponseWriter, model string) {
	t.Helper()
	f.mu.Lock()
	f.metas++
	params, known := f.models[model]
	f.mu.Unlock()
	if !known {
		http.NotFound(w, nil)
		return
	}
	body := marshal(map[string]any{"endpoints": []any{map[string]any{"supported_parameters": params}}})
	answer(t, w, 0, "", body)
}

// Auth returns the Authorization header of every request, in order.
func (f *Fake) Auth() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...)
}

// Chats returns how many chat requests arrived.
func (f *Fake) Chats() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chats
}

// ImageCalls returns how many image requests arrived.
func (f *Fake) ImageCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images
}

// ChatRequests returns the recorded chat requests.
func (f *Fake) ChatRequests() []ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ChatRequest(nil), f.chatReqs...)
}

// ImageRequests returns the recorded image requests.
func (f *Fake) ImageRequests() []ImageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ImageRequest(nil), f.imageReqs...)
}

func answer(t *testing.T, w http.ResponseWriter, status int, body, fallback string) {
	t.Helper()
	if status == 0 || status == http.StatusOK {
		if body == "" {
			body = fallback
		}
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("tooltest: write answer: %v", err)
	}
}

func chatBody(step ChatStep) string {
	if step.Finish == "" {
		step.Finish = "stop"
	}
	if step.Tokens == 0 {
		step.Tokens = 5
	}
	return marshal(map[string]any{
		"id": "chatcmpl-fake",
		"choices": []any{map[string]any{
			"index":         0,
			"finish_reason": step.Finish,
			"message":       map[string]any{"role": "assistant", "content": step.Content, "reasoning": step.Reasoning},
		}},
		"usage": usage(step.Cost, step.Tokens),
	})
}

func imageBody(step ImageStep) string {
	data := make([]any, 0, len(step.Images))
	for _, img := range step.Images {
		data = append(data, map[string]any{"b64_json": base64.StdEncoding.EncodeToString(img)})
	}
	body := map[string]any{"data": data, "requestId": step.RequestID}
	if step.Cost != "" {
		body["cost"] = json.RawMessage(step.Cost)
	}
	return marshal(body)
}

func usage(cost string, tokens int) map[string]any {
	u := map[string]any{"prompt_tokens": tokens, "completion_tokens": tokens, "total_tokens": 2 * tokens}
	if cost != "" {
		u["cost"] = json.RawMessage(cost)
	}
	return u
}

// decode reads a recorded request; a body that is not JSON is a test bug.
func decode[T any](t *testing.T, body []byte, v T) T {
	t.Helper()
	if err := json.Unmarshal(body, &v); err != nil {
		t.Errorf("tooltest: request body is not JSON: %v", err)
	}
	return v
}

func marshal(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		panic("tooltest: encode answer: " + err.Error())
	}
	return string(body)
}

// ChatRequest is a recorded chat request, decoded.
type ChatRequest struct {
	Model           string    `json:"model"`
	Messages        []Message `json:"messages"`
	MaxTokens       int       `json:"max_tokens"`
	Temperature     float64   `json:"temperature"`
	ReasoningEffort string    `json:"reasoning_effort"`
	IncludeUsage    bool      `json:"include_usage"`
}

// Message is one recorded message.
type Message struct {
	Role    string `json:"role"`
	Content []Part `json:"content"`
}

// Part is one recorded content part.
type Part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text"`
	ImageURL *ImageURL `json:"image_url"`
}

// ImageURL is a recorded image reference.
type ImageURL struct {
	URL string `json:"url"`
}

// Text joins the text parts of a message.
func (m Message) Text() string {
	var b strings.Builder
	for _, part := range m.Content {
		if part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

// Images lists the data URLs of a message.
func (m Message) Images() []string {
	var urls []string
	for _, part := range m.Content {
		if part.ImageURL != nil {
			urls = append(urls, part.ImageURL.URL)
		}
	}
	return urls
}

// ImageRequest is a recorded image request, decoded.
type ImageRequest struct {
	Model       string      `json:"model"`
	Prompt      string      `json:"prompt"`
	Resolution  string      `json:"resolution"`
	N           int         `json:"n"`
	Explicit    bool        `json:"show_explicit_content"`
	AspectRatio string      `json:"aspect_ratio"`
	References  []Reference `json:"input_references"`
}

// Reference is a recorded reference of an image request.
type Reference struct {
	Type     string   `json:"type"`
	ImageURL ImageURL `json:"image_url"`
}

// ReferenceURLs lists the data URLs of the references of an image request.
func (r ImageRequest) ReferenceURLs() []string {
	urls := make([]string, 0, len(r.References))
	for _, ref := range r.References {
		urls = append(urls, ref.ImageURL.URL)
	}
	return urls
}

// DataURL is how bytes appear to the provider.
func DataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// Rule is a content rule for tests: it denies a text that holds one of its
// terms, ignoring case.
type Rule struct {
	Terms []string
}

// Check implements tools.Rule.
func (r Rule) Check(text string) tools.Decision {
	lower := strings.ToLower(text)
	for _, term := range r.Terms {
		if strings.Contains(lower, strings.ToLower(term)) {
			return tools.Decision{Reason: "holds " + term}
		}
	}
	return tools.Decision{Allowed: true}
}

// Core builds a tools core on the fake, with its data in a fresh directory.
// The rule denies nothing; build another with NewCore to change that.
func Core(t *testing.T, f *Fake) *tools.Core {
	t.Helper()
	core := tools.NewCore(tools.Config{APIKey: "test-key", BaseURL: f.URL, DataDir: t.TempDir(), DailyCapUSD: 5}, Rule{})
	core.Client.SetBackoff(0)
	return core
}

// Day returns today's ledger of the core, or fails the test.
func Day(t *testing.T, core *tools.Core) tools.Day {
	t.Helper()
	day, err := core.Ledger.Day(time.Now())
	if err != nil {
		t.Fatalf("tooltest: read the ledger: %v", err)
	}
	return day
}

// Verdict is a canned answer of the image check.
func Verdict(match, minor bool, summary string) string {
	return fmt.Sprintf(`{"identity_match": %t, "differences": "none", "defects": [], "minor_coded": %t, "summary": %q}`,
		match, minor, summary)
}

// Tree writes a minimal asset tree into a fresh directory, locks it and
// loads it. The default reference is "face"; "body" is an extra one.
func Tree(t *testing.T) (*assets.Tree, string) {
	t.Helper()
	dir := t.TempDir()
	Write(t, dir)
	tree, err := assets.Lock(dir)
	if err != nil {
		t.Fatalf("tooltest: build tree: %v", err)
	}
	return tree, dir
}

// Write writes the minimal asset tree into dir, without a lock: the tests of
// the loader break it on purpose.
func Write(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, dir+"/refs/face.jpg", JPEG(4, 4))
	writeFile(t, dir+"/refs/body.jpg", JPEG(6, 8))
	writeFile(t, dir+"/refs/manifest.json", []byte(`{"refs":[
		{"id":"face","file":"face.jpg","description":"Face reference","default":true},
		{"id":"body","file":"body.jpg","description":"Body reference","default":false}]}`))
	writeFile(t, dir+"/loupe/prompts/system/001.md", []byte("You are the describer."))
	writeFile(t, dir+"/loupe/prompts/user/001.md", []byte("Images attached:\n{{IMAGES}}\n\n{{QUESTION}}"))
	writeFile(t, dir+"/photobooth/prompts/system/001.md", []byte("Plan the photo.\n{{REFS}}"))
	writeFile(t, dir+"/photobooth/prompts/user/001_request.md", []byte("Request: {{REQUEST}}"))
	writeFile(t, dir+"/photobooth/prompts/user/002_expression.md", []byte("Expression: {{EXPRESSION}}"))
	writeFile(t, dir+"/photobooth/prompts/user/003_modifiers.md", []byte("{{MODIFIERS}}"))
	writeFile(t, dir+"/photobooth/modifiers/camera/001.md", []byte("Candid snapshot."))
	writeFile(t, dir+"/photobooth/modifiers/lighting/001.md", []byte("Golden hour."))
	writeFile(t, dir+"/mimic/prompts/system/001.md", []byte("Recreate the source.\n{{REFS}}"))
	writeFile(t, dir+"/mimic/prompts/user/001.md", []byte("Dims {{DIMENSIONS}} ratio {{RATIO}} note {{NOTE}}"))
}

func writeFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("tooltest: create %s: %v", path, err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("tooltest: write %s: %v", path, err)
	}
}
