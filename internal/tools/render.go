package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
)

// Rules of the gate loop.
const (
	// MaxRegenerations is how often a failed identity check is answered with
	// a new image: two images at most in one run. A wish that fails costs
	// one image, not three.
	MaxRegenerations = 1
	// ReviewPassScore is the score a reviewed image needs to be accepted at
	// once. Below it the image is kept as a candidate and regenerated.
	ReviewPassScore = 80
)

// Defects the gate may name.
const (
	DefectHands    = "hands"
	DefectArtefact = "artefacts"
	DefectText     = "text"
)

// Verdict is the quality gate's structured answer about one generated image.
type Verdict struct {
	IdentityMatch bool     `json:"identity_match"`
	HairMatch     bool     `json:"hair_match"` // the hair colour is the reference's
	EyesMatch     bool     `json:"eyes_match"` // the eye colour is the reference's
	Differences   string   `json:"differences"`
	Defects       []string `json:"defects"`
	MinorCoded    bool     `json:"minor_coded"`
	MinorCue      string   `json:"minor_cue,omitempty"`  // the explicit cue behind minor_coded
	ApparentAge   int      `json:"apparent_age"`         // how old she looks, in years
	MinorNote     string   `json:"minor_note,omitempty"` // a cue too weak to count
	Summary       string   `json:"summary"`
	Score         int      `json:"score,omitempty"` // only with a review
	Advice        string   `json:"advice,omitempty"`
}

// Pass reports whether an image may be delivered: the face, the hair and
// the eyes match the reference, and nothing reads as minor-coded.
func (v Verdict) Pass() bool { return v.IdentityMatch && v.HairMatch && v.EyesMatch && !v.MinorCoded }

// GateRequest is one generated image to check.
type GateRequest struct {
	Tool      string // the calling tool: its ledger carries the check
	Image     []byte
	Reference []byte // the identity reference
	Review    bool
}

// Gater checks one generated image against the identity reference.
type Gater interface {
	Gate(ctx context.Context, req GateRequest) (Verdict, error)
}

// RenderRequest is one image to generate and check.
type RenderRequest struct {
	Tool    string        // "photobooth" or "mimic": the ledger and store name
	Prompt  string        // the finished prompt
	Ratio   string        // the aspect ratio, sent as the resolution
	Slug    string        // the base of the file name
	Refs    []*assets.Ref // attached to the image call; one must be the default
	Review  bool          // also score the image and regenerate under 80
	Sidecar func(Details) any
}

// Attempt is one generated image and what the gate said about it.
type Attempt struct {
	Number    int     `json:"number"`
	RequestID string  `json:"request_id,omitempty"`
	CostUSD   float64 `json:"cost_usd"`
	CostKnown bool    `json:"cost_known"`
	Verdict   Verdict `json:"verdict"`
	Accepted  bool    `json:"accepted"`
	LatencyMS int64   `json:"latency_ms"` // generation plus check
}

// Details of a run, for the sidecar.
type Details struct {
	Attempts  []Attempt `json:"attempts"`
	Verdict   Verdict   `json:"verdict"` // of the accepted image
	Prompt    string    `json:"prompt"`
	Ratio     string    `json:"ratio"`
	RefIDs    []string  `json:"refs"`
	CostUSD   float64   `json:"cost_usd"` // every image of the run, accepted or not
	CostKnown bool      `json:"cost_known"`
	RequestID string    `json:"request_id,omitempty"`
}

// Rendered is an accepted image, saved with its sidecar.
type Rendered struct {
	Details
	Path        string `json:"path"`
	SidecarPath string `json:"sidecar,omitempty"`
}

// Render generates the image, checks it, regenerates at most once on a
// failed identity check, and saves the accepted image with its sidecar. The
// identity reference is attached to every image call: without one nothing is
// generated (WR-017). An image that reads as minor-coded is discarded at
// once and never written. An image that could not be checked is not kept
// either (WR-028).
func Render(ctx context.Context, core *Core, gate Gater, req RenderRequest) (Rendered, *Result) {
	if !hasDefault(req.Refs) {
		return Rendered{}, refuse(CodeNoReference, "no identity reference was selected: nothing is generated without the face reference")
	}
	urls := make([]string, 0, len(req.Refs))
	ids := make([]string, 0, len(req.Refs))
	for _, ref := range req.Refs {
		urls = append(urls, ref.DataURL())
		ids = append(ids, ref.ID)
	}
	out := Rendered{Prompt: req.Prompt, Ratio: req.Ratio, RefIDs: ids}
	var (
		best        []byte
		bestVerdict Verdict
		bestNumber  int
	)
	for attempt := 1; attempt <= MaxRegenerations+1; attempt++ {
		image, failed := generate(ctx, core, gate, req, urls, attempt, &out.Details)
		if failed != nil {
			return out, failed
		}
		last := out.Attempts[len(out.Attempts)-1]
		if !last.Verdict.Pass() {
			continue
		}
		if best == nil || last.Verdict.Score > bestVerdict.Score {
			best, bestVerdict, bestNumber = image, last.Verdict, attempt
		}
		if !req.Review || last.Verdict.Score >= ReviewPassScore {
			break
		}
	}
	if best == nil {
		return out, refuse(CodeIdentityMismatch, mismatch(out.Attempts))
	}
	out.Verdict, out.RequestID = bestVerdict, out.Attempts[bestNumber-1].RequestID
	out.Attempts[bestNumber-1].Accepted = true
	saved, err := core.Store.Save(req.Tool, req.Slug, best, req.Sidecar(out.Details))
	if err != nil {
		return out, refuse(CodeIO, "the picture was made but not saved: "+err.Error())
	}
	out.Path, out.SidecarPath = saved.Image, saved.Sidecar
	return out, nil
}

// generate orders one image, records its cost and checks it.
func generate(ctx context.Context, core *Core, gate Gater, req RenderRequest, urls []string, number int, d *Details) ([]byte, *Result) {
	if failed := SpendAllowed(core); failed != nil {
		return nil, failed
	}
	size := core.Size(ctx, core.ImageModel, req.Ratio)
	res, err := core.Client.Image(ctx, nanogpt.ImageRequest{
		Model:       core.ImageModel,
		Prompt:      req.Prompt,
		Resolution:  size.Resolution,
		AspectRatio: size.AspectRatio,
		N:           1,
		Explicit:    true,
		References:  urls,
	})
	if err != nil {
		return nil, refusedImage(err)
	}
	recordErr := core.Record(Entry{Tool: req.Tool, Kind: KindImage, CostUSD: res.CostUSD, CostKnown: res.CostKnown, RequestID: res.RequestID})
	if recordErr != nil {
		return nil, refuse(CodeIO, "the spend ledger could not be written: "+recordErr.Error())
	}
	started := time.Now()
	verdict, err := gate.Gate(ctx, GateRequest{Tool: req.Tool, Image: res.Images[0], Reference: req.Refs[0].Data(), Review: req.Review})
	d.Attempts = append(d.Attempts, Attempt{
		Number:    number,
		RequestID: res.RequestID,
		CostUSD:   res.CostUSD,
		CostKnown: res.CostKnown,
		Verdict:   verdict,
		LatencyMS: time.Since(started).Milliseconds(),
	})
	d.CostUSD += res.CostUSD
	d.CostKnown = d.CostKnown || res.CostKnown
	if err != nil {
		return nil, refuse(CodeGateFailed, fmt.Sprintf("the picture was made (request %s, %s) but could not be checked, so it was not kept: %s",
			res.RequestID, nanogpt.FormatUSD(res.CostUSD), FromError(err).Reason))
	}
	if verdict.MinorCoded {
		// one verdict ends the wish: no second image is spent on it
		return nil, refuse(CodeMinorCoded, fmt.Sprintf("the picture was made and deleted unread: the check read it as minor-coded (%s, she looks about %d). %s",
			sentence(verdict.MinorCue), verdict.ApparentAge, sentence(verdict.Summary)))
	}
	return res.Images[0], nil
}

// SpendAllowed reports why no image may be ordered today, or nil. The image
// tools ask before they plan, so a day at its cap costs nothing further, and
// Render asks again before every image. An image without a cost from the
// provider makes the day's total unknown, which stops generation too: a cap
// cannot count what it is not told.
func SpendAllowed(core *Core) *Result {
	spend, err := core.Ledger.Spent(time.Now(), KindImage)
	if err != nil {
		return refuse(CodeIO, "the spend ledger could not be read, so no image was ordered: "+err.Error())
	}
	if spend.Unknown > 0 {
		return refuse(CodeSpendCap, fmt.Sprintf("%d of today's images came without a cost from the provider, so today's spend is unknown and nothing more is ordered today", spend.Unknown))
	}
	if spend.USD >= core.DailyCapUSD {
		return refuse(CodeSpendCap, fmt.Sprintf("today's %d images cost %s of the %s daily cap; nothing more is ordered today",
			spend.Count, nanogpt.FormatUSD(spend.USD), nanogpt.FormatUSD(core.DailyCapUSD)))
	}
	return nil
}

// refusedImage reports a failed image call. A refusal is stated with the
// reference: the picture was never asked for without it.
func refusedImage(err error) *Result {
	r := FromError(err)
	if r.ReasonCode == string(nanogpt.ReasonRefused) {
		r.Reason = "the provider refused the picture with the reference attached (" + r.Reason + "); nothing was generated without the reference."
	}
	return &r
}

// mismatch names what differed in the last rejected image.
func mismatch(attempts []Attempt) string {
	last := attempts[len(attempts)-1]
	differed := sentence(last.Verdict.Differences)
	if !last.Verdict.HairMatch || !last.Verdict.EyesMatch {
		differed = strings.TrimSpace(differed + " " + "the hair or the eye colour is not the reference's")
	}
	return fmt.Sprintf("%d images were made and none passed the identity check against the face reference; the last one differed: %s. Nothing was sent.",
		len(attempts), differed)
}

func sentence(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return "nothing was said about it"
	}
	return s
}

func hasDefault(refs []*assets.Ref) bool {
	for _, ref := range refs {
		if ref != nil && ref.Default {
			return true
		}
	}
	return false
}

func refuse(code, reason string) *Result { return &Result{ReasonCode: code, Reason: reason} }
