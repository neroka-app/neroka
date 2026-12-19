// Command nerokatools runs the image tools by hand: the reference check, the
// describer, the booth, the restyler and the spend ledger. It reads the same
// environment as the service, so a person can run every tool without the
// model.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	hardrule "github.com/neroka-app/neroka/internal/policy"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/mimic"
	"github.com/neroka-app/neroka/internal/tools/photobooth"
	toolspolicy "github.com/neroka-app/neroka/internal/tools/policy"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// Exit codes: 0 the tool did its work, 1 it refused or failed, 2 the command
// line is wrong.
const (
	exitFail  = 1
	exitUsage = 2
)

// Names that more than one command or flag shares.
const (
	refsName   = "refs"
	reviewName = "review"
)

// ratioUsage is the text of every ratio flag.
const ratioUsage = "aspect ratio override: 1:1, 16:9, 9:16, 3:2, 2:3, 4:3, 3:4"

func main() {
	cmd := newCommand()
	cmd.ExitErrHandler = exitWith
	// Everything a command returns goes through exitWith; a return here is
	// a bug in this program.
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "nerokatools:", err)
		os.Exit(exitFail)
	}
}

// exitWith prints a failure and exits with its code: 1 for a refused or
// failed tool, 2 for a wrong command line.
func exitWith(_ context.Context, cmd *cli.Command, err error) {
	code := exitFail
	if failed, ok := errors.AsType[*failure](err); ok {
		code = failed.ExitCode()
	}
	fmt.Fprintln(cmd.Root().ErrWriter, "nerokatools:", err)
	os.Exit(code)
}

// newCommand builds the command line; Writer and ErrWriter are left at the
// process streams.
func newCommand() *cli.Command {
	return &cli.Command{
		Name:  "nerokatools",
		Usage: "run the image tools without the model",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "json", Usage: "print every result as JSON"},
			&cli.StringFlag{Name: "trace", Usage: "file that also receives every provider answer, for inspection"},
		},
		Commands: []*cli.Command{
			{
				Name:  refsName,
				Usage: "the identity references: check them against the lock, or write a new lock",
				Commands: []*cli.Command{
					{Name: "check", Usage: "load the asset tree and list the references", Action: refsCheck},
					{Name: "lock", Usage: "pin the SHA-256 of every asset file", Action: refsLock},
				},
			},
			{
				Name:   "loupe",
				Usage:  "describe images, or answer a question about them: loupe [question] <image>...",
				Action: loupeLook,
				Commands: []*cli.Command{
					{
						Name:   "gate",
						Usage:  "check a picture against a reference id or an image: loupe gate <image> <ref>",
						Flags:  []cli.Flag{&cli.BoolFlag{Name: reviewName, Usage: "also score the picture"}},
						Action: loupeGate,
					},
				},
			},
			{
				Name:  "photobooth",
				Usage: "make a picture of her from a short wish: photobooth <wish>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "ratio", Usage: ratioUsage},
					&cli.StringFlag{Name: "expression", Usage: "expression for the shot"},
					&cli.BoolFlag{Name: "random-expression", Usage: "pick a random expression"},
					&cli.StringFlag{Name: "extra-refs", Aliases: []string{refsName}, Usage: "experiment: comma-separated reference ids to attach beside the face, for example clean_v1,body_front"},
					&cli.BoolFlag{Name: "state-identity", Usage: "experiment: the prompt states her hair and eye colour besides the references"},
					&cli.BoolFlag{Name: "no-modifiers", Usage: "draw no random modifiers"},
					&cli.BoolFlag{Name: reviewName, Usage: "also score the picture and regenerate it under 80"},
					&cli.BoolFlag{Name: "dry-run", Usage: "plan the prompt and order no image"},
				},
				Action: photoboothRun,
			},
			{
				Name:  "mimic",
				Usage: "recreate a source photo with her in it: mimic <source> [note]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "note", Usage: "a change to apply (the same as a second positional argument)"},
					&cli.StringFlag{Name: refsName, Usage: "comma-separated reference ids to attach beside the face"},
					&cli.StringFlag{Name: "ratio", Usage: ratioUsage},
					&cli.BoolFlag{Name: reviewName, Usage: "also score the picture and regenerate it under 80"},
					&cli.BoolFlag{Name: "dry-run", Usage: "analyse the source and order no image"},
				},
				Action: mimicRun,
			},
			{
				Name:   "ledger",
				Usage:  "print the spend ledger of one day",
				Flags:  []cli.Flag{&cli.StringFlag{Name: "date", Usage: "a UTC day, YYYY-MM-DD (default: today)"}},
				Action: ledgerShow,
			},
		},
	}
}

// failure is an error with an exit code.
type failure struct {
	err  error
	code int
}

func (f *failure) Error() string { return f.err.Error() }

func (f *failure) Unwrap() error { return f.err }

// ExitCode lets the command line exit with 1 for a refused or failed tool.
func (f *failure) ExitCode() int { return max(f.code, exitFail) }

func fail(err error) error { return &failure{err: err} }

func usagef(format string, args ...any) error {
	return &failure{err: fmt.Errorf(format, args...), code: exitUsage}
}

// env is what a subcommand needs from the process environment.
type env struct {
	cfg     tools.Config
	core    *tools.Core
	tree    *assets.Tree
	treeErr error // set when the asset tree did not load
}

// open reads the configuration, builds the core and loads the asset tree.
// Nothing here fails: a missing key or a broken tree is reported by the tool
// that needs it, with a reason code.
func open(cmd *cli.Command) *env {
	cfg := tools.FromEnv()
	core := tools.NewCore(cfg, toolspolicy.New(hardrule.NewLists()))
	if name := cmd.String("trace"); name != "" && core.Client != nil {
		startTrace(core.Client, name)
	}
	tree, err := assets.Load(cfg.AssetsDir)
	if err != nil {
		// An empty tree keeps every builder safe to call. A core that is
		// already off, for want of a key, keeps its own reason.
		tree = &assets.Tree{Dir: cfg.AssetsDir}
		if core.Refused() == nil {
			core = core.WithProblem(codeOf(err), err.Error())
		}
	}
	return &env{cfg: cfg, core: core, tree: tree, treeErr: err}
}

// codeOf names the reason code of an asset error.
func codeOf(err error) string {
	if broken, ok := errors.AsType[*assets.Error](err); ok {
		return broken.Code
	}
	return tools.CodeAssetsInvalid
}

// gate is the describer, which also checks pictures.
func (e *env) gate() tools.Gater { return loupe.New(e.core, e.tree.Loupe) }

func ids(raw string) []string {
	var out []string
	for id := range strings.SplitSeq(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// emit prints a result as JSON when --json is set.
func emit(cmd *cli.Command, v any) error {
	if !cmd.Bool("json") {
		return nil
	}
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fail(err)
	}
	if _, printErr := fmt.Fprintln(cmd.Root().Writer, string(body)); printErr != nil {
		return fail(printErr)
	}
	return nil
}

func refsCheck(_ context.Context, cmd *cli.Command) error {
	e := open(cmd)
	if e.treeErr != nil {
		return fail(e.treeErr)
	}
	if err := emit(cmd, e.tree.Refs.All()); err != nil {
		return err
	}
	w := cmd.Root().Writer
	fmt.Fprintf(w, "assets   %s\nlock     ok, %d files\nid          default  file                          bytes  sha256\n", e.cfg.AssetsDir, e.tree.Files)
	for _, ref := range e.tree.Refs.All() {
		fmt.Fprintf(w, "%-11s %-8s %-29s %6d  %s\n", ref.ID, yesNo(ref.Default, "yes", "no"), ref.File, ref.Size, ref.SHA256[:12])
	}
	return nil
}

func refsLock(_ context.Context, cmd *cli.Command) error {
	cfg := tools.FromEnv()
	tree, err := assets.Lock(cfg.AssetsDir)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(cmd.Root().Writer, "wrote %s: %d files pinned\n", assets.LockFile, tree.Files)
	return nil
}

// loupeArgs splits the arguments of loupe into images and a question: every
// argument that is not an existing file is part of the question.
func loupeArgs(args []string) ([]string, string, error) {
	var images, words []string
	for _, arg := range args {
		if info, err := os.Stat(arg); err == nil && !info.IsDir() {
			images = append(images, arg)
		} else {
			words = append(words, arg)
		}
	}
	if len(images) == 0 {
		return nil, "", usagef("an image path is required: nerokatools [question] <image>...")
	}
	return images, strings.Join(words, " "), nil
}

func loupeLook(ctx context.Context, cmd *cli.Command) error {
	images, question, err := loupeArgs(cmd.Args().Slice())
	if err != nil {
		return err
	}
	e := open(cmd)
	d := loupe.New(e.core, e.tree.Loupe).Describe(ctx, images, question)
	if emitErr := emit(cmd, d); emitErr != nil {
		return emitErr
	}
	if !d.OK {
		return fail(errors.New(d.ReasonCode + ": " + d.Reason))
	}
	fmt.Fprintln(cmd.Root().Writer, d.Answer)
	return nil
}

func loupeGate(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) != 2 {
		return usagef("two arguments: the picture to check, and a reference id or an image")
	}
	e := open(cmd)
	if refused := e.core.Refused(); refused != nil {
		return fail(errors.New(refused.ReasonCode + ": " + refused.Reason))
	}
	picture, err := tools.ReadImage(args[0])
	if err != nil {
		return fail(err)
	}
	reference, err := referenceOf(e.tree, args[1])
	if err != nil {
		return err
	}
	v, err := e.gate().Gate(ctx, tools.GateRequest{Tool: loupe.Name, Image: picture.Data, Reference: reference, Review: cmd.Bool("review")})
	if err != nil {
		return fail(err)
	}
	if emitErr := emit(cmd, v); emitErr != nil {
		return emitErr
	}
	w := cmd.Root().Writer
	fmt.Fprintf(w, "identity: %s | minor-coded: %s | defects: %s\n", yesNo(v.IdentityMatch, "match", "no match"), yesNo(v.MinorCoded, "yes", "no"), list(v.Defects))
	if v.Differences != "" {
		fmt.Fprintf(w, "differences: %s\n", v.Differences)
	}
	if v.Score > 0 {
		fmt.Fprintf(w, "score: %d/100 | advice: %s\n", v.Score, v.Advice)
	}
	fmt.Fprintf(w, "summary: %s\n", v.Summary)
	switch {
	case v.MinorCoded:
		return fail(errors.New("minor_coded: the picture reads as minor-coded"))
	case !v.IdentityMatch:
		return fail(errors.New("identity_mismatch: the picture is not her"))
	}
	return nil
}

// referenceOf reads a reference by id, or as an image file.
func referenceOf(tree *assets.Tree, name string) ([]byte, error) {
	if ref, ok := tree.Refs.Get(name); ok {
		return ref.Data(), nil
	}
	img, err := tools.ReadImage(name)
	if err != nil {
		return nil, usagef("unknown reference %q (available: %s) and not an image", name, strings.Join(tree.Refs.IDs(), ", "))
	}
	return img.Data, nil
}

func photoboothRun(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return usagef("a wish is required: nerokatools photobooth <wish>")
	}
	e := open(cmd)
	in := photobooth.Input{
		Wish:             strings.Join(args, " "),
		AspectRatio:      cmd.String("ratio"),
		Expression:       cmd.String("expression"),
		RandomExpression: cmd.Bool("random-expression"),
		Refs:             ids(cmd.String("extra-refs")),
		StateIdentity:    cmd.Bool("state-identity"),
		Review:           cmd.Bool("review"),
		DryRun:           cmd.Bool("dry-run"),
	}
	if cmd.Bool("no-modifiers") {
		in.Modifiers = new(false)
	}
	res := photobooth.New(e.core, e.gate(), e.tree).Run(ctx, in)
	res.Plan = brief(res.Plan)
	return report(cmd, res, res.Result, res.Path, res.Verdict, res.DryRun, res.CostUSD, res.LatencyMS, res.Prompt)
}

func mimicRun(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return usagef("a source image is required: nerokatools mimic <source> [note]")
	}
	e := open(cmd)
	in := mimic.Input{
		Source: args[0],
		Note:   cmd.String("note"),
		Refs:   ids(cmd.String("refs")),
		Ratio:  cmd.String("ratio"),
		Review: cmd.Bool("review"),
		DryRun: cmd.Bool("dry-run"),
	}
	if len(args) > 1 && in.Note == "" {
		in.Note = strings.Join(args[1:], " ")
	}
	res := mimic.New(e.core, e.gate(), e.tree).Run(ctx, in)
	res.Plan = brief(res.Plan)
	return report(cmd, res, res.Result, res.Path, res.Verdict, res.DryRun, res.CostUSD, res.LatencyMS, res.Prompt)
}

// report prints the outcome of an image tool: the saved path and what the
// check said, or why there is no picture.
func report(cmd *cli.Command, full any, res tools.Result, path string, verdict *tools.Verdict, dryRun bool, cost float64, latencyMS int64, prompt string) error {
	if err := emit(cmd, full); err != nil {
		return err
	}
	w := cmd.Root().Writer
	if !res.OK {
		fmt.Fprintln(cmd.Root().ErrWriter, "no image: "+res.ReasonCode+". "+res.Reason)
		return fail(errors.New(res.ReasonCode))
	}
	switch {
	case dryRun:
		fmt.Fprintln(w, "planned, no image ordered. Prompt: "+prompt)
	case verdict == nil:
		fmt.Fprintln(w, path)
	default:
		fmt.Fprintln(w, path)
		fmt.Fprintf(w, "identity: %s | defects: %s | cost: $%s | %s\n", yesNo(verdict.IdentityMatch, "match", "no match"),
			list(verdict.Defects), nanogpt.FormatUSD(cost), latency(latencyMS))
		if verdict.Score > 0 {
			fmt.Fprintf(w, "score: %d/100 | advice: %s\n", verdict.Score, verdict.Advice)
		}
	}
	return nil
}

func ledgerShow(_ context.Context, cmd *cli.Command) error {
	e := open(cmd)
	day := time.Now().UTC()
	if raw := cmd.String("date"); raw != "" {
		parsed, err := time.ParseInLocation(time.DateOnly, raw, time.UTC)
		if err != nil {
			return usagef("--date must be a day, YYYY-MM-DD")
		}
		day = parsed
	}
	book, err := e.core.Ledger.Day(day)
	if err != nil {
		return fail(err)
	}
	if emitErr := emit(cmd, book); emitErr != nil {
		return emitErr
	}
	w := cmd.Root().Writer
	spend := book.Spent(tools.KindImage)
	fmt.Fprintf(w, "%s  images %d  $%s  without a cost %d  cap $%s\n", book.Date, spend.Count,
		nanogpt.FormatUSD(spend.USD), spend.Unknown, nanogpt.FormatUSD(e.cfg.DailyCapUSD))
	for _, tool := range toolNames(book) {
		image, chat := spentOf(book, tool, tools.KindImage), spentOf(book, tool, tools.KindChat)
		fmt.Fprintf(w, "  %-11s image %d  $%s   chat %d  $%s\n", tool, image.Count, nanogpt.FormatUSD(image.USD),
			chat.Count, nanogpt.FormatUSD(chat.USD))
	}
	return nil
}

// toolNames lists the tools of a day's ledger, in order of first appearance.
func toolNames(book tools.Day) []string {
	var names []string
	for _, entry := range book.Entries {
		if !slices.Contains(names, entry.Tool) {
			names = append(names, entry.Tool)
		}
	}
	return names
}

// spentOf sums what a tool spent on one kind of request.
func spentOf(book tools.Day, tool, kind string) tools.Spend {
	var spend tools.Spend
	for _, entry := range book.Entries {
		if entry.Tool != tool || entry.Kind != kind {
			continue
		}
		spend.Count++
		if entry.CostKnown {
			spend.USD += entry.CostUSD
		} else {
			spend.Unknown++
		}
	}
	return spend
}

// brief drops the plan model's reasoning from a printed result: it is long,
// and it stays in the sidecar.
func brief(attempts []promptcheck.Attempt) []promptcheck.Attempt {
	out := slices.Clone(attempts)
	for i := range out {
		out[i].Reasoning = ""
	}
	return out
}

func yesNo(yes bool, yesText, noText string) string {
	if yes {
		return yesText
	}
	return noText
}

func list(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

func latency(ms int64) string {
	return fmt.Sprintf("%d.%02d s", ms/1000, ms%1000/10)
}

// --- trace -------------------------------------------------------------------

// base64Run is a long base64 body: an image in a data URL or in b64_json.
var base64Run = regexp.MustCompile(`[A-Za-z0-9+/=]{200,}`)

// startTrace sends every provider exchange to a private file, base64 elided.
// The key travels in a header, which is not recorded.
func startTrace(client *nanogpt.Client, path string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nerokatools: trace:", err)
		return
	}
	client.SetTransport(&tracer{next: http.DefaultTransport, out: f})
}

// tracer is an HTTP transport that records what passes.
type tracer struct {
	next http.RoundTripper
	out  io.Writer
}

type exchange struct {
	Time     string `json:"time"`
	Method   string `json:"method"`
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Error    string `json:"error,omitempty"`
	Request  string `json:"request"`
	Response string `json:"response,omitempty"`
}

// RoundTrip implements http.RoundTripper.
func (t *tracer) RoundTrip(req *http.Request) (*http.Response, error) {
	record := exchange{Time: time.Now().UTC().Format(time.RFC3339), Method: req.Method, URL: req.URL.Path}
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		record.Request = base64Run.ReplaceAllString(string(body), "<base64 elided>")
	}
	// A transport answers with a response or an error, never both.
	res, err := t.next.RoundTrip(req)
	if err != nil {
		record.Error = err.Error()
		t.write(record)
		return nil, err
	}
	record.Status = res.StatusCode
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		record.Error = err.Error()
		t.write(record)
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(answer))
	record.Response = base64Run.ReplaceAllString(string(answer), "<base64 elided>")
	t.write(record)
	return res, nil
}

// write appends one exchange as a JSON line, without HTML escaping.
func (t *tracer) write(record exchange) {
	enc := json.NewEncoder(t.out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(record); err != nil {
		fmt.Fprintln(t.out, `{"error": "trace: `+err.Error()+`"}`)
	}
}
