package tools

import (
	"errors"
	"unicode/utf8"

	"github.com/neroka-app/neroka/internal/nanogpt"
)

// Reason codes of a failed tool call. The provider codes
// (refused_by_provider, timeout, rate_limited, invalid_response, http_status,
// unreachable, canceled) come from a nanogpt.Error and are passed on as they
// are. silence is the worst failure, so every refusal and failure has one.
const (
	CodeDisabled         = "disabled"          // no API key
	CodeConfiguration    = "configuration"     // a variable is wrong
	CodeAssetsInvalid    = "assets_invalid"    // the asset tree is missing or wrong
	CodeAssetsChanged    = "assets_changed"    // the asset tree differs from its lock
	CodePolicy           = "policy"            // the hard content rule
	CodeMinorCoded       = "minor_coded"       // the gate read the image as minor-coded
	CodeSpendCap         = "spend_cap"         // the day's image spend reached the cap
	CodeInvalidInput     = "invalid_input"     // the wish, the image or an option
	CodePlanInvalid      = "plan_invalid"      // three plans failed validation
	CodeIdentityMismatch = "identity_mismatch" // every image failed the identity check
	CodeGateFailed       = "gate_failed"       // the image could not be checked, so it was not kept
	CodeNoReference      = "no_reference"      // no identity reference: nothing is generated
	CodeIO               = "io"                // the ledger or the store failed
)

// MaxText is the longest text a tool puts into the chat model's context.
const MaxText = 600

// Result says whether a tool call succeeded and, when not, why.
type Result struct {
	OK         bool   `json:"ok"`
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// RequestID is the provider's id of the failed call, when it gave one.
	RequestID string `json:"request_id,omitempty"`
}

// RefusalCodes are the reasons a tool refused: a rule of the service, the
// day's cap, the provider's filter or the gate. Anything else is a failure.
var RefusalCodes = []string{CodePolicy, CodeMinorCoded, CodeSpendCap, CodeNoReference, string(nanogpt.ReasonRefused)}

// Fail is a result that says why nothing could be done.
func Fail(code, reason string) Result {
	return Result{ReasonCode: code, Reason: reason}
}

// FromError turns an error into a result. A provider error keeps its reason
// code; anything else is an io failure.
func FromError(err error) Result {
	if provider, ok := errors.AsType[*nanogpt.Error](err); ok {
		return Result{ReasonCode: string(provider.Reason), Reason: provider.Plain(), RequestID: provider.RequestID}
	}
	return Fail(CodeIO, err.Error())
}

// Clip shortens s to at most MaxText characters.
func Clip(s string) string {
	if utf8.RuneCountInString(s) <= MaxText {
		return s
	}
	runes := []rune(s)
	return string(runes[:MaxText-3]) + "..."
}
