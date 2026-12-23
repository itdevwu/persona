package outboundvoice

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	// MaxBriefSourceFacts bounds how many factual anchor strings may be attached to a structured outbound brief.
	MaxBriefSourceFacts = 20
	// MaxBriefSourceFactsBytes bounds the total UTF-8 bytes across all source_facts items.
	MaxBriefSourceFactsBytes = 8000
	// MaxBriefSingleAskBytes bounds the UTF-8 byte length of single_ask.
	MaxBriefSingleAskBytes = 500
	// MaxBriefPriorThreadBytes bounds the UTF-8 byte length of prior_thread_ref.
	MaxBriefPriorThreadBytes = 200
	// MaxIntentRefs bounds the number of structured references on message_send intent.
	MaxIntentRefs = 16
	// MaxIntentDecisionEvidenceBytes bounds decision_evidence UTF-8 bytes.
	MaxIntentDecisionEvidenceBytes = 2000
	// MaxIntentAudienceHintBytes bounds audience_hint UTF-8 bytes.
	MaxIntentAudienceHintBytes = 160
	// MaxIntentRefFieldBytes bounds per-field length on intent refs.
	MaxIntentRefFieldBytes = 500
)

// ValidBriefMsgType reports whether msgType is empty or one of the closed outbound brief message types.
func ValidBriefMsgType(msgType string) bool {
	switch msgType {
	case "", "notify", "ask", "reply", "handoff", "announce":
		return true
	default:
		return false
	}
}

// ValidateAndNormalizeBrief validates the optional structured brief fields on message_send
// and returns trimmed/normalized values ready for linting and durable storage.
func ValidateAndNormalizeBrief(msgType, singleAsk string, sourceFacts []string, priorThreadRef string) (string, string, []string, string, error) {
	if !utf8.ValidString(msgType) {
		return "", "", nil, "", errors.New("msg_type must be valid UTF-8")
	}
	normType := strings.TrimSpace(msgType)
	if !ValidBriefMsgType(normType) {
		return "", "", nil, "", fmt.Errorf("invalid msg_type %q: must be one of notify, ask, reply, handoff, announce", normType)
	}

	if !utf8.ValidString(singleAsk) || len(singleAsk) > MaxBriefSingleAskBytes || strings.ContainsRune(singleAsk, 0) {
		return "", "", nil, "", fmt.Errorf("single_ask must be valid UTF-8 without NUL bytes and at most %d bytes", MaxBriefSingleAskBytes)
	}
	normAsk := strings.TrimSpace(singleAsk)

	if !utf8.ValidString(priorThreadRef) || len(priorThreadRef) > MaxBriefPriorThreadBytes || strings.ContainsRune(priorThreadRef, 0) {
		return "", "", nil, "", fmt.Errorf("prior_thread_ref must be valid UTF-8 without NUL bytes and at most %d bytes", MaxBriefPriorThreadBytes)
	}
	normPrior := strings.TrimSpace(priorThreadRef)

	if len(sourceFacts) > MaxBriefSourceFacts {
		return "", "", nil, "", fmt.Errorf("source_facts allows at most %d items", MaxBriefSourceFacts)
	}
	totalBytes := 0
	var normFacts []string
	for _, raw := range sourceFacts {
		if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
			return "", "", nil, "", errors.New("source_facts items must be valid UTF-8 without NUL bytes")
		}
		totalBytes += len(raw)
		if totalBytes > MaxBriefSourceFactsBytes {
			return "", "", nil, "", fmt.Errorf("source_facts total length must be at most %d bytes", MaxBriefSourceFactsBytes)
		}
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			normFacts = append(normFacts, trimmed)
		}
	}
	return normType, normAsk, normFacts, normPrior, nil
}

// BuildLintSource joins normalized source_facts into a newline-separated reference block
// passed to voicelint.WithSource + voicelint.WithSourceOnlyFacts.
// single_ask is intentionally excluded so brief instructions never act as ground-truth facts
// (preventing false NEW_NUMBER/NEW_STATUS blocks when source_facts is empty and blocking
// commitment or entity-swap bypasses via single_ask).
func BuildLintSource(sourceFacts []string) string {
	lines := make([]string, 0, len(sourceFacts))
	for _, f := range sourceFacts {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, "\n")
}

// ValidateRawIntentRef validates raw un-trimmed reference fields BEFORE normalization so leading
// or trailing whitespace, control characters, NUL bytes, or unsafe URL schemes fail closed.
func ValidateRawIntentRef(id, title, rawURL, missingURLReason string) (outboundcompose.IntentRef, error) {
	for _, field := range []string{id, title, rawURL, missingURLReason} {
		if !utf8.ValidString(field) || strings.ContainsRune(field, 0) || len(field) > MaxIntentRefFieldBytes {
			return outboundcompose.IntentRef{}, fmt.Errorf("intent.refs fields must be valid UTF-8 without NUL bytes and at most %d bytes", MaxIntentRefFieldBytes)
		}
	}
	if rawURL != "" && (strings.TrimSpace(rawURL) != rawURL || !visiblewrite.IsSafeHTTPURL(rawURL)) {
		return outboundcompose.IntentRef{}, errors.New("intent.refs url must use http or https without control or whitespace characters")
	}
	return outboundcompose.NewIntentRef(id, title, rawURL, missingURLReason), nil
}

// ValidateAndNormalizeMessageSendIntent validates the optional first-class intent payload on
// message_send, preserving missing_url_reason whenever a reference omits a URL and rejecting
// unsafe URL schemes or malformed strings.
func ValidateAndNormalizeMessageSendIntent(
	purposeRaw, requestedAction string,
	disclosableFacts []string,
	refs []outboundcompose.IntentRef,
	decisionEvidence, audienceHint string,
) (
	purpose visiblewrite.IntentPurpose,
	normAction string,
	normFacts []string,
	normRefs []outboundcompose.IntentRef,
	normEvidence, normAudienceHint string,
	err error,
) {
	if purpose, err = ValidateMessageSendPurpose(purposeRaw); err != nil {
		return
	}
	if !utf8.ValidString(requestedAction) || len(requestedAction) > MaxBriefSingleAskBytes || strings.ContainsRune(requestedAction, 0) {
		err = fmt.Errorf("intent.requested_action must be valid UTF-8 without NUL bytes and at most %d bytes", MaxBriefSingleAskBytes)
		return
	}
	normAction = strings.TrimSpace(requestedAction)

	if !utf8.ValidString(decisionEvidence) || len(decisionEvidence) > MaxIntentDecisionEvidenceBytes || strings.ContainsRune(decisionEvidence, 0) {
		err = fmt.Errorf("intent.decision_evidence must be valid UTF-8 without NUL bytes and at most %d bytes", MaxIntentDecisionEvidenceBytes)
		return
	}
	normEvidence = strings.TrimSpace(decisionEvidence)

	if !utf8.ValidString(audienceHint) || len(audienceHint) > MaxIntentAudienceHintBytes || strings.ContainsRune(audienceHint, 0) {
		err = fmt.Errorf("intent.audience_hint must be valid UTF-8 without NUL bytes and at most %d bytes", MaxIntentAudienceHintBytes)
		return
	}
	normAudienceHint = strings.TrimSpace(audienceHint)

	if len(disclosableFacts) > MaxBriefSourceFacts {
		err = fmt.Errorf("intent.disclosable_facts allows at most %d items", MaxBriefSourceFacts)
		return
	}
	totalBytes := 0
	for _, raw := range disclosableFacts {
		if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
			err = errors.New("intent.disclosable_facts items must be valid UTF-8 without NUL bytes")
			return
		}
		totalBytes += len(raw)
		if totalBytes > MaxBriefSourceFactsBytes {
			err = fmt.Errorf("intent.disclosable_facts total length must be at most %d bytes", MaxBriefSourceFactsBytes)
			return
		}
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			normFacts = append(normFacts, trimmed)
		}
	}

	if len(refs) > MaxIntentRefs {
		err = fmt.Errorf("intent.refs allows at most %d items", MaxIntentRefs)
		return
	}
	for _, r := range refs {
		for _, field := range []string{r.ID(), r.Title(), r.URL(), r.MissingURLReason()} {
			if !utf8.ValidString(field) || strings.ContainsRune(field, 0) || len(field) > MaxIntentRefFieldBytes {
				err = fmt.Errorf("intent.refs fields must be valid UTF-8 without NUL bytes and at most %d bytes", MaxIntentRefFieldBytes)
				return
			}
		}
		if r.URL() != "" && !visiblewrite.IsSafeHTTPURL(r.URL()) {
			err = errors.New("intent.refs url must use http or https")
			return
		}
		if r.Valid() {
			normRefs = append(normRefs, r)
		}
	}
	return
}
