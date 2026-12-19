package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"

	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

const (
	story   = "A camera propped on a low wall with a timer took the photo, the device outside the frame."
	plan    = `{"prompt": "The woman from the reference image stands on a rooftop. ` + story + `", "aspect_ratio": "3:4"}`
	verdict = `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded": false, "summary": "A woman on a rooftop."}`
)

// output is what the command line wrote.
type output struct {
	out string
	err string
}

// paths is the data directory of a test and a picture written in it.
type paths struct {
	data    string
	picture string
}

// command runs the command line and returns what it wrote to stdout and to
// stderr.
func command(t *testing.T, args ...string) (output, error) {
	t.Helper()
	cmd := newCommand()
	var out, outErr bytes.Buffer
	cmd.Writer, cmd.ErrWriter = &out, &outErr
	cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	err := cmd.Run(t.Context(), append([]string{"nerokatools"}, args...))
	return output{out: out.String(), err: outErr.String()}, err
}

// exitCode is the code a failed command line exits with.
func exitCode(err error) int {
	if failed, ok := errors.AsType[*failure](err); ok {
		return failed.ExitCode()
	}
	return 0
}

// point configures the command line for a fake provider and a fresh data
// directory, and writes a picture into it.
func point(t *testing.T, f *tooltest.Fake, key string) paths {
	t.Helper()
	data := t.TempDir()
	t.Setenv(tools.EnvAPIKey, key)
	t.Setenv(tools.EnvBaseURL, f.URL)
	t.Setenv(config.EnvDataDir, data)
	t.Setenv(tools.EnvAssetsDir, filepath.Join(data, "assets"))
	picture := filepath.Join(data, "shot.jpg")
	if err := os.WriteFile(picture, tooltest.JPEG(40, 30), 0o600); err != nil {
		t.Fatal(err)
	}
	return paths{data: data, picture: picture}
}

func TestCommand(t *testing.T) {
	chat := []tooltest.ChatStep{
		{Content: "A picture of a room."},   // loupe
		{Content: "A picture of a room."},   // loupe --json
		{Content: verdict},                  // loupe gate
		{Content: plan},                     // photobooth dry run
		{Content: plan}, {Content: verdict}, // photobooth
		{Content: plan}, {Content: verdict}, // mimic
	}
	images := []tooltest.ImageStep{
		{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09", RequestID: "img-1"},
		{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09", RequestID: "img-2"},
	}
	f := tooltest.New(t, chat, images)
	p := point(t, f, "test-key")

	// The references: no tree yet, then a locked one.
	if _, err := command(t, "refs", "check"); err == nil || !strings.Contains(err.Error(), tools.CodeAssetsInvalid) {
		t.Fatalf("check without assets: %v", err)
	}
	tooltest.Write(t, filepath.Join(p.data, "assets"))
	if printed, err := command(t, "refs", "lock"); err != nil || !strings.Contains(printed.out, "13 files pinned") {
		t.Fatalf("lock: %q, %v", printed.out, err)
	}
	if printed, err := command(t, "refs", "check"); err != nil || !strings.Contains(printed.out, "face        yes") || !strings.Contains(printed.out, "body        no") {
		t.Fatalf("check: %q, %v", printed.out, err)
	}

	// The describer, with the question first or last.
	if printed, err := command(t, "loupe", "what is this?", p.picture); err != nil || printed.out != "A picture of a room.\n" {
		t.Fatalf("loupe: %q, %v", printed.out, err)
	}
	if printed, err := command(t, "loupe", "--json", p.picture, "and now?"); err != nil || !strings.Contains(printed.out, `"answer": "A picture of a room."`) {
		t.Fatalf("loupe --json: %q, %v", printed.out, err)
	}
	if printed, err := command(t, "loupe", "gate", p.picture, "face"); err != nil || !strings.Contains(printed.out, "identity: match") ||
		!strings.Contains(printed.out, "summary: A woman on a rooftop.") {
		t.Fatalf("loupe gate: %q, %v", printed.out, err)
	}

	// The booth: a plan without an image, then a picture.
	if printed, err := command(t, "photobooth", "--dry-run", "me on a rooftop"); err != nil || !strings.HasPrefix(printed.out, "planned, no image ordered.") || f.ImageCalls() != 0 {
		t.Fatalf("photobooth dry run: %q, %v", printed.out, err)
	}
	if printed, err := command(t, "photobooth", "--no-modifiers", "me on a rooftop"); err != nil || !strings.Contains(printed.out, "images/photobooth/photobooth-") ||
		!strings.Contains(printed.out, "identity: match | defects: none | cost: $0.0900") {
		t.Fatalf("photobooth: %q, %v", printed.out, err)
	}
	if printed, err := command(t, "mimic", "--json", p.picture, "same light"); err != nil || !strings.Contains(printed.out, `"dimensions": "40x30"`) ||
		!strings.Contains(printed.out, `"aspect_ratio": "4:3"`) {
		t.Fatalf("mimic: %q, %v", printed.out, err)
	}

	// The ledger of the day.
	if printed, err := command(t, "ledger"); err != nil || !strings.Contains(printed.out, "images 2  $0.1800") ||
		!strings.Contains(printed.out, "photobooth  image 1  $0.0900   chat 3") || !strings.Contains(printed.out, "mimic       image 1  $0.0900   chat 2") {
		t.Fatalf("ledger: %q, %v", printed.out, err)
	}
	if _, err := command(t, "ledger", "--date", "yesterday"); exitCode(err) != exitUsage {
		t.Fatalf("ledger --date: %v, want a usage error", err)
	}
}

// The experiment switches reach the tool: extra references are attached
// beside the face, and her hair and eyes are named in the plan request and
// so in the prompt.
func TestPhotoboothExperimentSwitches(t *testing.T) {
	f := tooltest.New(t, []tooltest.ChatStep{{Content: plan}, {Content: plan}}, nil)
	p := point(t, f, "test-key")
	tooltest.Write(t, filepath.Join(p.data, "assets"))
	if _, err := command(t, "refs", "lock"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	printed, err := command(t, "photobooth", "--dry-run", "--extra-refs", "body", "--state-identity", "me on a rooftop")
	if err != nil || !strings.HasPrefix(printed.out, "planned, no image ordered. Prompt: ") || !strings.Contains(printed.out, "copper red hair and blue eyes") {
		t.Fatalf("dry run: %q, %v", printed.out, err)
	}
	if asked := f.ChatRequests()[0].Messages[1].Text(); !strings.Contains(asked, "copper red") || !strings.Contains(asked, "blue") {
		t.Errorf("the plan request does not name her hair and eyes: %q", asked)
	}
	printed, err = command(t, "photobooth", "--json", "--dry-run", "--extra-refs", "body", "--state-identity", "me on a rooftop")
	if err != nil || !strings.Contains(printed.out, `"face"`) || !strings.Contains(printed.out, `"body"`) || !strings.Contains(printed.out, "copper red hair and blue eyes") {
		t.Fatalf("--json: %q, %v", printed.out, err)
	}
}

func TestTraceRecordsExchanges(t *testing.T) {
	f := tooltest.New(t, []tooltest.ChatStep{{Content: "Seen."}}, nil)
	p := point(t, f, "test-key")
	tooltest.Write(t, filepath.Join(p.data, "assets"))
	if _, err := command(t, "refs", "lock"); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(p.data, "trace.jsonl")
	if _, err := command(t, "--trace", trace, "loupe", p.picture); err != nil {
		t.Fatalf("loupe: %v", err)
	}
	body, err := os.ReadFile(trace)
	if err != nil || !strings.Contains(string(body), `"url":"/api/v1/chat/completions"`) || !strings.Contains(string(body), "<base64 elided>") ||
		len(body) > 4000 || strings.Contains(string(body), "test-key") {
		t.Errorf("trace of %d bytes, err %v: the exchange must be there, short and without the key", len(body), err)
	}
}

func TestFailuresArePlain(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	p := point(t, f, "")
	if printed, err := command(t, "photobooth", "me on a rooftop"); exitCode(err) != exitFail ||
		!strings.Contains(err.Error(), tools.CodeDisabled) || !strings.Contains(printed.err, tools.EnvAPIKey) {
		t.Fatalf("without a key: err %v, stderr %q", err, printed.err)
	}
	if _, err := command(t, "photobooth"); exitCode(err) != exitUsage {
		t.Fatalf("a missing wish: %v, want a usage error", err)
	}
	if _, err := command(t, "loupe"); exitCode(err) != exitUsage {
		t.Fatalf("a missing image: %v, want a usage error", err)
	}
	if _, err := command(t, "mimic", filepath.Join(p.data, "gone.jpg")); exitCode(err) != exitFail {
		t.Fatalf("a missing source: %v, want exit 1", err)
	}
}
