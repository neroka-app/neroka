// Package nanogpt is a small client for the two NanoGPT endpoints the image
// tools use: chat completions with image parts, and image generation with
// reference images. Every failed call carries a stable reason code.
package nanogpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Timeouts for one attempt. Image generation can take minutes on a busy
// provider queue; a timed-out attempt is never repeated, because the provider
// may have finished and billed it.
const (
	ChatTimeout  = 240 * time.Second
	ImageTimeout = 600 * time.Second
)

// Attempts is the maximum number of attempts per call: the first try plus two
// retries on 429, 5xx and connection errors. A 4xx content error is never
// retried.
const Attempts = 3

// Paths of the two endpoints under the base URL.
const (
	ChatPath  = "/api/v1/chat/completions"
	ImagePath = "/api/v1/images"
)

const (
	// maxResponseBytes caps what is read from a response: a few base64 images.
	maxResponseBytes = 64 << 20
	// maxMessageRunes keeps a provider message to one line of a sane length.
	maxMessageRunes = 300
)

// Reason is a stable reason code for a failed call.
type Reason string

// Reason codes.
const (
	ReasonRefused         Reason = "refused_by_provider" // a content filter: not retried
	ReasonTimeout         Reason = "timeout"             // the attempt deadline passed: not retried
	ReasonRateLimited     Reason = "rate_limited"        // HTTP 429: retried
	ReasonInvalidResponse Reason = "invalid_response"    // 2xx without a usable body: not retried
	ReasonHTTPStatus      Reason = "http_status"         // another non-2xx status: 5xx retried, 4xx not
	ReasonUnreachable     Reason = "unreachable"         // no or broken connection: retried
	ReasonCanceled        Reason = "canceled"            // the caller ended the call
)

// Error is a failed call. Reason is always set; RequestID is set when a
// response arrived, so a charge can be looked up after a failure.
type Error struct {
	Reason    Reason
	Status    int    // HTTP status, 0 when there was no response
	Code      string // error code from the response body, when present
	Type      string // error type from the response body, when present
	Message   string // the provider's message, or what went wrong
	Attempts  int    // attempts made
	RequestID string // X-Request-ID of the last attempt, when there was one
	// Region says the provider does not serve the model from where we ask.
	// It comes and goes: one call is refused, the next is served.
	Region bool
	Err    error
}

// SetTransport replaces the HTTP transport, for tests and for a trace.
func (c *Client) SetTransport(rt http.RoundTripper) { c.http.Transport = rt }

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("nanogpt: %s (http %d, attempt %d of %d): %s", e.Reason, e.Status, e.Attempts, Attempts, e.Plain())
	}
	return fmt.Sprintf("nanogpt: %s (attempt %d of %d): %s", e.Reason, e.Attempts, Attempts, e.Plain())
}

// Plain is the provider's message on one line, for a result she can state.
func (e *Error) Plain() string {
	if e.Message == "" {
		return "no detail from the provider"
	}
	return e.Message
}

// Unwrap exposes the underlying error to errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Err }

// Client calls NanoGPT. The zero value is not usable.
type Client struct {
	base          string
	key           string
	http          *http.Client
	backoff       time.Duration
	regionBackoff time.Duration
}

// New builds a client for the base URL and the API key.
func New(baseURL, apiKey string) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), key: apiKey, http: &http.Client{}, backoff: time.Second, regionBackoff: RegionBackoff}
}

// SetBackoff changes the delay before a retry. It is for tests.
func (c *Client) SetBackoff(d time.Duration) { c.backoff = d }

// SetRegionBackoff changes the delay before a retry after a region refusal.
// It is for tests.
func (c *Client) SetRegionBackoff(d time.Duration) { c.regionBackoff = d }

// ImageURL is an inline image: an HTTPS URL or a base64 data URL.
type ImageURL struct {
	URL string `json:"url"`
}

// Part is one content part of a message.
type Part struct {
	Type     string    `json:"type"` // "text" or "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content []Part `json:"content"`
}

// Text builds a message of one text part.
func Text(role, text string) Message {
	return Message{Role: role, Content: []Part{{Type: "text", Text: text}}}
}

// WithImages builds a message from a text part followed by image parts, in
// order. The data URLs come from tools.DataURL or assets.Ref.DataURL.
func WithImages(role, text string, dataURLs ...string) Message {
	content := make([]Part, 0, len(dataURLs)+1)
	content = append(content, Part{Type: "text", Text: text})
	for _, url := range dataURLs {
		content = append(content, Part{Type: "image_url", ImageURL: &ImageURL{URL: url}})
	}
	return Message{Role: role, Content: content}
}

// ChatRequest is one chat completion.
type ChatRequest struct {
	Model           string
	Messages        []Message
	MaxTokens       int
	Temperature     float64
	ReasoningEffort string // "low", "high" or "max"
}

// wireChatRequest always asks for usage, so the cost is in the answer.
type wireChatRequest struct {
	Model           string    `json:"model"`
	Messages        []Message `json:"messages"`
	MaxTokens       int       `json:"max_tokens"`
	Temperature     float64   `json:"temperature"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	IncludeUsage    bool      `json:"include_usage"`
}

// Usage is what a call consumed, as the provider reports it.
type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	CostKnown        bool    `json:"cost_known"`
}

// Add sums another usage into this one.
func (u *Usage) Add(other Usage) {
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
	if other.CostKnown {
		u.CostUSD += other.CostUSD
		u.CostKnown = true
	}
}

type wireUsage struct {
	PromptTokens     int  `json:"prompt_tokens"`
	CompletionTokens int  `json:"completion_tokens"`
	TotalTokens      int  `json:"total_tokens"`
	Cost             cost `json:"cost"`
}

func (w wireUsage) usage() Usage {
	return Usage{
		PromptTokens:     w.PromptTokens,
		CompletionTokens: w.CompletionTokens,
		TotalTokens:      w.TotalTokens,
		CostUSD:          w.Cost.usd,
		CostKnown:        w.Cost.known,
	}
}

// cost is an amount of USD. NanoGPT reports it as a number or as a numeric
// string; a malformed one reads as absent, never as a failed call.
type cost struct {
	usd   float64
	known bool
}

func (c *cost) UnmarshalJSON(raw []byte) error {
	v, parseErr := strconv.ParseFloat(strings.Trim(strings.TrimSpace(string(raw)), `"`), 64)
	c.usd, c.known = v, parseErr == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
	return nil
}

// pricing names the attempt that was billed. After a model fallback it is
// not the first attempt, whose id the X-Request-ID header keeps.
type pricing struct {
	RequestID string `json:"requestId"`
	Cost      cost   `json:"cost"`
}

type chatResponse struct {
	ID      string       `json:"id"`
	Choices []chatChoice `json:"choices"`
	Usage   wireUsage    `json:"usage"`
	Pricing pricing      `json:"x_nanogpt_pricing"`
}

type chatChoice struct {
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatMessage struct {
	Content          *string `json:"content"`
	Reasoning        string  `json:"reasoning"`
	ReasoningContent string  `json:"reasoning_content"`
}

// ChatResult is a completed chat call.
type ChatResult struct {
	Content      string // the first choice, trimmed
	Reasoning    string // the model's reasoning, when it is returned
	FinishReason string
	Truncated    bool // the answer was cut off by max_tokens
	Usage        Usage
	RequestID    string
}

// Chat posts a chat completion. Image parts go in as data URLs.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (ChatResult, error) {
	payload := wireChatRequest{
		Model:           req.Model,
		Messages:        req.Messages,
		MaxTokens:       req.MaxTokens,
		Temperature:     req.Temperature,
		ReasoningEffort: req.ReasoningEffort,
		IncludeUsage:    true,
	}
	var res chatResponse
	m, err := c.post(ctx, ChatPath, payload, &res, ChatTimeout)
	if err != nil {
		return ChatResult{}, err
	}
	if len(res.Choices) == 0 {
		return ChatResult{Usage: res.Usage.usage(), RequestID: firstNonBlank(res.ID, m.header.Get("X-Request-ID"))},
			&Error{Reason: ReasonInvalidResponse, Message: "no choice in the answer", Attempts: m.attempts}
	}
	choice := res.Choices[0]
	out := ChatResult{
		Reasoning:    firstNonBlank(choice.Message.Reasoning, choice.Message.ReasoningContent),
		FinishReason: choice.FinishReason,
		Truncated:    choice.FinishReason == "length",
		Usage:        res.Usage.usage(),
		RequestID:    firstNonBlank(res.ID, res.Pricing.RequestID, m.header.Get("X-Request-ID")),
	}
	if choice.Message.Content != nil {
		out.Content = strings.TrimSpace(*choice.Message.Content)
	}
	switch {
	case choice.FinishReason == "content_filter":
		return out, &Error{Reason: ReasonRefused, Message: "finish_reason content_filter", Attempts: m.attempts}
	case out.Content == "" && choice.FinishReason == "length":
		return out, &Error{Reason: ReasonInvalidResponse, Message: "the answer was cut off by max_tokens", Attempts: m.attempts}
	case out.Content == "":
		return out, &Error{Reason: ReasonInvalidResponse, Message: "empty answer", Attempts: m.attempts}
	}
	return out, nil
}

// Reference is one reference image of an image call.
type Reference struct {
	Type     string   `json:"type"`
	ImageURL ImageURL `json:"image_url"`
}

// ImageRequest is one image generation. The size fields follow what
// ImageParameters says the model takes.
type ImageRequest struct {
	Model       string
	Prompt      string
	Resolution  string   // a ratio such as "3:4", or a tier such as "1k"
	AspectRatio string   // set when the model takes the ratio apart from the resolution
	N           int      // number of images
	Explicit    bool     // show_explicit_content
	References  []string // data URLs, in order
}

type wireImageRequest struct {
	Model       string      `json:"model"`
	Prompt      string      `json:"prompt"`
	Resolution  string      `json:"resolution,omitempty"`
	AspectRatio string      `json:"aspect_ratio,omitempty"`
	N           int         `json:"n,omitempty"`
	Explicit    bool        `json:"show_explicit_content,omitempty"`
	References  []Reference `json:"input_references,omitempty"`
}

type imageResponse struct {
	Data             []imageData  `json:"data"`
	Cost             cost         `json:"cost"`
	RequestID        string       `json:"requestId"`
	RemainingBalance *json.Number `json:"remainingBalance"`
	Pricing          pricing      `json:"x_nanogpt_pricing"`
}

type imageData struct {
	B64JSON string `json:"b64_json"`
}

// ImageResult is a completed image call.
type ImageResult struct {
	Images           [][]byte // decoded, in order
	CostUSD          float64
	CostKnown        bool
	RequestID        string
	RemainingBalance float64
	BalanceKnown     bool
}

var base64Clean = strings.NewReplacer("\n", "", "\r", "")

// Image generates images from a prompt and reference images. The references
// are data URLs, in order.
func (c *Client) Image(ctx context.Context, req ImageRequest) (ImageResult, error) {
	refs := make([]Reference, 0, len(req.References))
	for _, url := range req.References {
		refs = append(refs, Reference{Type: "image_url", ImageURL: ImageURL{URL: url}})
	}
	payload := wireImageRequest{
		Model:       req.Model,
		Prompt:      req.Prompt,
		Resolution:  req.Resolution,
		AspectRatio: req.AspectRatio,
		N:           req.N,
		Explicit:    req.Explicit,
		References:  refs,
	}
	var res imageResponse
	m, err := c.post(ctx, ImagePath, payload, &res, ImageTimeout)
	if err != nil {
		return ImageResult{}, err
	}
	spent := res.Cost
	if !spent.known {
		spent = res.Pricing.Cost
	}
	balance, _ := amount(res.RemainingBalance)
	out := ImageResult{
		CostUSD:          spent.usd,
		CostKnown:        spent.known,
		RequestID:        firstNonBlank(res.RequestID, res.Pricing.RequestID, m.header.Get("X-Request-ID")),
		RemainingBalance: balance,
		BalanceKnown:     res.RemainingBalance != nil,
	}
	if len(res.Data) == 0 {
		return out, &Error{Reason: ReasonInvalidResponse, Message: "no image in the answer", Attempts: m.attempts}
	}
	for _, item := range res.Data {
		decoded, decodeErr := base64.StdEncoding.DecodeString(base64Clean.Replace(item.B64JSON))
		if decodeErr != nil {
			return out, &Error{Reason: ReasonInvalidResponse, Message: "the image is not valid base64", Attempts: m.attempts, Err: decodeErr}
		}
		out.Images = append(out.Images, decoded)
	}
	return out, nil
}

// amount reads a number that NanoGPT reports as a number or as a numeric
// string. A malformed one counts as absent.
func amount(n *json.Number) (float64, bool) {
	if n == nil {
		return 0, false
	}
	v, err := n.Float64()
	return v, err == nil
}

// ImageParameters is what an image model takes for its size, as its public
// endpoint metadata lists it. A model either accepts ratios as resolutions
// (Seedream 5.0 Pro: "1:1", "3:4", ...) or takes them in aspect_ratio beside
// a tier such as "1k" (Seedream 5.5).
type ImageParameters struct {
	Resolutions  []string `json:"resolutions"`
	AspectRatios []string `json:"aspect_ratio"`
}

type modelEndpoints struct {
	Endpoints []modelEndpoint `json:"endpoints"`
}

type modelEndpoint struct {
	SupportedParameters ImageParameters `json:"supported_parameters"`
}

// ImageParameters reads the size parameters of an image model. The route is
// public: the key is not sent.
func (c *Client) ImageParameters(ctx context.Context, model string) (ImageParameters, error) {
	body, err := c.get(ctx, ImagePath+"/models/"+model+"/endpoints")
	if err != nil {
		return ImageParameters{}, err
	}
	var out modelEndpoints
	if parseErr := json.Unmarshal(body, &out); parseErr != nil || len(out.Endpoints) == 0 {
		return ImageParameters{}, &Error{Reason: ReasonInvalidResponse, Message: "the model metadata is not the expected JSON", Attempts: 1, Err: parseErr}
	}
	return out.Endpoints[0].SupportedParameters, nil
}

// get reads a public route once.
func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidResponse, Message: "build request", Attempts: 1, Err: err}
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return nil, transportError(ctx, err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		e := statusError(res.StatusCode, raw)
		e.Attempts, e.RequestID = 1, res.Header.Get("X-Request-ID")
		return nil, e
	}
	return raw, nil
}

// meta is what a completed attempt knows beyond the body.
type meta struct {
	header   http.Header
	attempts int
}

// post sends the payload until it succeeds or the reason says stop, and
// decodes the answer into out.
func (c *Client) post(ctx context.Context, path string, payload, out any, timeout time.Duration) (meta, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return meta{}, &Error{Reason: ReasonInvalidResponse, Message: "encode request", Attempts: 1, Err: err}
	}
	var last *Error
	for attempt := 1; attempt <= Attempts; attempt++ {
		if attempt > 1 {
			// a region refusal clears on its own time: a minute, not a moment
			delay := c.backoff << (attempt - 2)
			if last.Region {
				delay = c.regionBackoff
			}
			if sleep(ctx, delay) != nil {
				break
			}
		}
		m, raw, err := c.once(ctx, path, body, timeout)
		if err == nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return meta{}, &Error{Reason: ReasonInvalidResponse, Message: "the answer is not the expected JSON", Attempts: attempt, Err: err}
			}
			m.attempts = attempt
			return m, nil
		}
		last = err
		last.Attempts = attempt
		if !last.retryable() || ctx.Err() != nil {
			break
		}
	}
	if last == nil {
		last = &Error{Reason: ReasonCanceled, Message: "canceled before the answer"}
	}
	return meta{}, last
}

// retryable reports whether another attempt can succeed. A refusal, a
// timeout, an unusable answer and a cancellation end the call at once.
func (e *Error) retryable() bool {
	switch e.Reason {
	case ReasonRateLimited, ReasonUnreachable:
		return true
	case ReasonHTTPStatus:
		return e.Status >= 500
	case ReasonRefused:
		return e.Region
	case ReasonTimeout, ReasonInvalidResponse, ReasonCanceled:
		return false
	}
	return false
}

// once makes one attempt with its own deadline.
func (c *Client) once(ctx context.Context, path string, body []byte, timeout time.Duration) (meta, []byte, *Error) {
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return meta{}, nil, &Error{Reason: ReasonInvalidResponse, Message: "build request", Attempts: 1, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return meta{}, nil, transportError(ctx, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return meta{}, nil, transportError(ctx, err)
	}
	m := meta{header: res.Header}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		e := statusError(res.StatusCode, raw)
		e.RequestID = res.Header.Get("X-Request-ID")
		return m, raw, e
	}
	if e := embeddedError(raw); e != nil {
		e.RequestID = res.Header.Get("X-Request-ID")
		return m, raw, e
	}
	return m, raw, nil
}

// transportError names why no answer arrived: the caller's cancellation, a
// deadline, or a broken connection.
func transportError(ctx context.Context, err error) *Error {
	switch {
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return &Error{Reason: ReasonCanceled, Message: "canceled", Err: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Reason: ReasonTimeout, Message: "the provider did not answer in time", Err: err}
	default:
		return &Error{Reason: ReasonUnreachable, Message: oneLine(err.Error()), Err: err}
	}
}

type errorObject struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

// statusError classifies a non-2xx answer.
func statusError(status int, raw []byte) *Error {
	e := &Error{Reason: ReasonHTTPStatus, Status: status}
	if obj, ok := probe(raw); ok {
		fill(e, raw, obj["error"])
	}
	switch {
	case regionLike(e.Code, e.Type, e.Message):
		e.Reason, e.Region = ReasonRefused, true
	case status == http.StatusTooManyRequests:
		e.Reason = ReasonRateLimited
	case refusalLike(e.Code, e.Type, e.Message):
		e.Reason = ReasonRefused
	case status >= 500:
		e.Reason = ReasonHTTPStatus
	default:
		e.Reason = ReasonHTTPStatus // a 4xx that is no filter
	}
	return e
}

// probe reads a JSON object out of a body, if the body is one.
func probe(raw []byte) (map[string]json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return nil, false
	}
	return obj, true
}

// embeddedError reads an error object out of a 2xx body, which some upstream
// routes return instead of a status.
func embeddedError(raw []byte) *Error {
	obj, ok := probe(raw)
	if !ok {
		return nil
	}
	field, has := obj["error"]
	if text := strings.TrimSpace(string(field)); !has || text == "" || text == "null" || text == `""` {
		return nil
	}
	e := &Error{Reason: ReasonInvalidResponse}
	fill(e, raw, field)
	switch {
	case regionLike(e.Code, e.Type, e.Message):
		e.Reason, e.Region = ReasonRefused, true
	case refusalLike(e.Code, e.Type, e.Message):
		e.Reason = ReasonRefused
	default:
	}
	return e
}

// fill copies the error code, type and message out of a response body, whose
// error field is either a string or an object.
func fill(e *Error, raw []byte, field json.RawMessage) {
	obj, ok := probe(raw)
	if !ok {
		return
	}
	e.Code, e.Type = fieldText(obj["code"]), fieldText(obj["type"])
	e.Message = oneLine(fieldText(obj["message"]))
	var object errorObject
	if json.Unmarshal(field, &object) == nil {
		e.Code = firstNonBlank(object.Code, e.Code)
		e.Type = firstNonBlank(object.Type, e.Type)
		e.Message = firstNonBlank(oneLine(object.Message), e.Message)
		return
	}
	if text := fieldText(field); text != "" {
		e.Message = firstNonBlank(e.Message, oneLine(text))
	}
}

// fieldText reads a text field of a JSON object, or "".
func fieldText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

// refusalWords are the codes and phrases OpenAI-compatible hosts use for a
// content filter. A 4xx that carries one is a refusal, never retried.
var refusalWords = []string{
	"content_filter", "content filter", "content_policy", "content policy", "safety", "moderation",
	"explicit", "nsfw", "sensitive", "blocked", "unsafe", "inappropriate", "violat",
}

// RegionBackoff is how long a call waits before it tries again after the
// provider said the model is not served from here.
const RegionBackoff = time.Minute

// regionWords are the codes and phrases for a model the provider does not
// serve from where we ask.
var regionWords = []string{
	"unavailable_in_country", "region_blocked", "not available in your region", "not available in your location",
	"isn't available in your location", "not available in your country", "unavailable in your region",
}

// regionLike reports whether an error says the model is not served from
// where we ask. It is a refusal that is tried again.
func regionLike(fields ...string) bool {
	for _, field := range fields {
		field = strings.ToLower(field)
		for _, word := range regionWords {
			if strings.Contains(field, word) {
				return true
			}
		}
	}
	return false
}

// refusalLike reports whether an error looks like a content filter.
func refusalLike(fields ...string) bool {
	for _, field := range fields {
		lower := strings.ToLower(field)
		for _, word := range refusalWords {
			if strings.Contains(lower, word) {
				return true
			}
		}
	}
	return false
}

// sleep waits for d or until the call is canceled.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// oneLine collapses whitespace and keeps the first maxMessageRunes characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxMessageRunes {
		return s
	}
	cut := 0
	for range maxMessageRunes {
		_, size := utf8.DecodeRuneInString(s[cut:])
		cut += size
	}
	return s[:cut] + "..."
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// FormatUSD renders a cost with the four decimals a ledger line uses.
func FormatUSD(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) }
