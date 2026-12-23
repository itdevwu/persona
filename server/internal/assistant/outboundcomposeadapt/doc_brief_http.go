package outboundcomposeadapt

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	docBriefHTTPMaxBytes         = 1 << 20
	docBriefHTTPMaxBodyRunes     = 100000
	docBriefHTTPMaxAskRunes      = 100000
	docBriefHTTPMaxHeaderRunes   = 512
	docBriefHTTPMaxDocKeyBytes   = 512
	docBriefHTTPMaxRevisionBytes = 128
)

// RegisterDocBriefRoute binds POST /api/v1/assistant/outbound/doc-brief lazily onto handle without
// widening outboundcomposeadapt.Host.
func RegisterDocBriefRoute(handle func(string, http.HandlerFunc), get func() *Component) {
	if handle == nil {
		return
	}
	handle(assistantwire.RouteOutboundDocBrief, func(w http.ResponseWriter, r *http.Request) {
		var comp *Component
		if get != nil {
			comp = get()
		}
		comp.HandleDocBriefPrepare(w, r)
	})
}

// HandleDocBriefPrepare serves POST /api/v1/assistant/outbound/doc-brief as a strictly read-only
// preparation and read-back verification endpoint (zero external writes, zero approval cards, zero
// credential changes, zero disk ledger writes).
func (c *Component) HandleDocBriefPrepare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		apierr.Write(w, http.StatusMethodNotAllowed, errors.New(http.StatusText(http.StatusMethodNotAllowed)))
		return
	}
	if !requestrole.OwnFullDevice(r) || r.Header.Get(assistantwire.ExtensionHeader) != "" {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	if r.Body == nil {
		writeDocBriefBadRequest(w)
		return
	}
	var in assistantwire.OutboundDocBriefRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, docBriefHTTPMaxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeDocBriefDecodeError(w, err)
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			writeDocBriefDecodeError(w, err)
			return
		}
		writeDocBriefBadRequest(w)
		return
	}
	req, ok := buildDocBriefRequestFromHTTP(in)
	if !ok {
		writeDocBriefBadRequest(w)
		return
	}
	res := c.PrepareControlledDoc(r.Context(), req)
	if res.InvalidActionID() {
		writeDocBriefBadRequest(w)
		return
	}
	if res.RevisionConflict() {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeDocBriefRevisionConflict, errors.New(http.StatusText(http.StatusConflict)))
		return
	}
	mode := outboundcompose.NormalizeMode(res.Outcome().Mode())
	reason := res.Outcome().FallbackReason().String()
	if mode == outboundcompose.ModeOff {
		reason = "mode_off"
	}
	finalDoc := res.FinalDoc()
	apierr.WriteJSON(w, assistantwire.OutboundDocBriefResponse{
		FinalDoc:         finalDoc,
		Applied:          res.Applied(),
		Mode:             mode.String(),
		RawBodySHA256:    sha256HexString(in.RawBody),
		FinalDocSHA256:   sha256HexString(finalDoc),
		AudienceRegister: req.AudienceRegister().String(),
		Reason:           reason,
		Outcome:          res.Outcome().Kind().String(),
		ActionID:         connectorwire.OutboundEventID(res.ActionID()),
		PreSendWarnings:  res.PreSendWarnings(),
		ReadbackVerdict:  res.ReadbackVerdict(),
	})
}

func buildDocBriefRequestFromHTTP(in assistantwire.OutboundDocBriefRequest) (DocBriefRequest, bool) {
	if !isSafeDocBodyText(in.RawBody) || utf8.RuneCountInString(in.RawBody) > docBriefHTTPMaxBodyRunes ||
		!isSafeDocBodyText(in.Ask) || utf8.RuneCountInString(in.Ask) > docBriefHTTPMaxAskRunes ||
		!isSafeDocBodyText(in.WrittenContent) || utf8.RuneCountInString(in.WrittenContent) > docBriefHTTPMaxBodyRunes ||
		!isSafeDocRefHeader(in.Title) || utf8.RuneCountInString(in.Title) > docBriefHTTPMaxHeaderRunes ||
		!isSafeDocRefHeader(in.ChatTitle) || utf8.RuneCountInString(in.ChatTitle) > docBriefHTTPMaxHeaderRunes ||
		!isSafeDocRefHeader(in.DocKey) || len(in.DocKey) > docBriefHTTPMaxDocKeyBytes ||
		!isValidDocRevisionToken(in.BaseRevision) ||
		!isValidDocRevisionToken(in.CurrentRevision) {
		return DocBriefRequest{}, false
	}
	if in.WrittenContent != "" && strings.TrimSpace(in.WrittenContent) == "" {
		return DocBriefRequest{}, false
	}
	if in.ReadbackFormat != "" && !in.ReadbackFormat.Valid() {
		return DocBriefRequest{}, false
	}
	if in.ActionID != "" && (!in.ActionID.Valid() || strings.TrimSpace(string(in.ActionID)) != string(in.ActionID)) {
		return DocBriefRequest{}, false
	}
	purpose := visiblewrite.PurposeProposalReview
	explicitTopPurpose := false
	if raw := strings.TrimSpace(in.Purpose); raw != "" {
		parsed, ok := visiblewrite.ParseIntentPurpose(raw)
		if !ok {
			return DocBriefRequest{}, false
		}
		purpose = parsed
		explicitTopPurpose = true
	}
	op := outboundcompose.DocOpNew
	if raw := strings.TrimSpace(in.Operation); raw != "" {
		parsed, ok := outboundcompose.ParseDocOperation(raw)
		if !ok {
			return DocBriefRequest{}, false
		}
		op = parsed
	}
	reg := visiblewrite.RegisterExecutive
	if raw := strings.TrimSpace(in.AudienceRegister); raw != "" {
		parsed, ok := visiblewrite.ParseAudienceRegister(raw)
		if !ok {
			return DocBriefRequest{}, false
		}
		reg = parsed
	}

	var docIntent *outboundcompose.OutboundIntent
	hasExplicitIntentContent := false
	if in.Intent != nil {
		if in.Intent.Purpose != "" && !in.Intent.Purpose.Valid() {
			return DocBriefRequest{}, false
		}
		if len(in.Intent.Refs) > outboundvoice.MaxIntentRefs {
			return DocBriefRequest{}, false
		}
		rawRefs := make([]outboundcompose.IntentRef, 0, len(in.Intent.Refs))
		for _, r := range in.Intent.Refs {
			if !isSafeDocRefHeader(string(r.ID)) || !isSafeDocRefHeader(r.Title) ||
				!isSafeDocRefHeader(r.URL) || !isSafeDocRefHeader(r.MissingURLReason) {
				return DocBriefRequest{}, false
			}
			validatedRef, refErr := outboundvoice.ValidateRawIntentRef(string(r.ID), r.Title, r.URL, r.MissingURLReason)
			if refErr != nil {
				return DocBriefRequest{}, false
			}
			if validatedRef.Valid() {
				rawRefs = append(rawRefs, validatedRef)
			}
		}
		if !isSafeDocBodyText(in.Intent.RequestedAction) ||
			!isSafeDocBodyText(in.Intent.DecisionEvidence) ||
			!isSafeDocRefHeader(in.Intent.AudienceHint) {
			return DocBriefRequest{}, false
		}
		for _, fact := range in.Intent.DisclosableFacts {
			if !isSafeDocBodyText(fact) {
				return DocBriefRequest{}, false
			}
		}
		intentPurpose, normAct, normFacts, normRefs, normEv, normCue, err := outboundvoice.ValidateAndNormalizeMessageSendIntent(
			string(in.Intent.Purpose),
			in.Intent.RequestedAction,
			in.Intent.DisclosableFacts,
			rawRefs,
			in.Intent.DecisionEvidence,
			in.Intent.AudienceHint,
		)
		if err != nil {
			return DocBriefRequest{}, false
		}
		if !explicitTopPurpose && intentPurpose.Valid() {
			purpose = intentPurpose
		}
		if len(normFacts) > 0 || normAct != "" || len(normRefs) > 0 {
			effPurpose := intentPurpose
			if !effPurpose.Valid() {
				if explicitTopPurpose {
					effPurpose = purpose
				} else {
					effPurpose = visiblewrite.PurposeInform
				}
			}
			effAction := normAct
			if len(normFacts) > 0 || normAct != "" {
				effAction = cmp.Or(normAct, in.Ask)
			}
			rec := outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, reg, visiblewrite.PrivacyExternalShared, normCue)
			df := make([]outboundcompose.DisclosableFact, 0, len(normFacts))
			for _, f := range normFacts {
				df = append(df, outboundcompose.NewDisclosableFact(f, visiblewrite.EpistemicObserved, "caller_intent"))
			}
			intentOpts := []outboundcompose.OutboundIntentOption{
				outboundcompose.WithIntentContext(in.Title, ""),
				outboundcompose.WithRequestedAction(effAction),
				outboundcompose.WithDisclosableFacts(df),
				outboundcompose.WithIntentRefs(normRefs),
				outboundcompose.WithDecisionEvidence(normEv),
			}
			built := outboundcompose.NewOutboundIntent(rec, effPurpose, intentOpts...)
			docIntent = &built
			hasExplicitIntentContent = len(normFacts) > 0 || normAct != ""
		}
	}

	if !hasExplicitIntentContent && strings.TrimSpace(in.RawBody) == "" {
		return DocBriefRequest{}, false
	}

	opts := []DocBriefRequestOption{
		WithDocBriefAudienceRegister(reg),
		WithDocBriefSkipLedgerRecord(true),
		WithDocBriefVerbatim(in.Verbatim),
		WithDocBriefUserEdited(in.UserEdited),
		withDocBriefStrictActionID(true),
	}
	if in.Title != "" {
		opts = append(opts, WithDocBriefDocTitle(in.Title))
	}
	if in.DocKey != "" {
		opts = append(opts, WithDocBriefDocKey(in.DocKey))
	}
	if in.ChatTitle != "" {
		opts = append(opts, WithDocBriefChatTarget("", "", in.ChatTitle))
	}
	if in.Ask != "" {
		opts = append(opts, WithDocBriefAsk(in.Ask))
	}
	if in.ActionID != "" {
		opts = append(opts, WithDocBriefActionID(string(in.ActionID.Normalize())))
	}
	if docIntent != nil {
		opts = append(opts, WithDocBriefIntent(*docIntent))
	}
	if in.BaseRevision != "" {
		opts = append(opts, WithDocBriefBaseRevision(in.BaseRevision))
	}
	if in.CurrentRevision != "" {
		opts = append(opts, WithDocBriefCurrentRevision(in.CurrentRevision))
	}
	if in.WrittenContent != "" {
		fmtName := string(in.ReadbackFormat)
		if fmtName == "" {
			fmtName = string(assistantwire.DocReadbackFormatMarkdown)
		}
		opts = append(opts, WithDocBriefWrittenContent(in.WrittenContent, fmtName))
	}
	return NewDocBriefRequest("", "", purpose, op, in.RawBody, opts...), true
}

func isSafeDocBodyText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r != '\n' && r != '\r' && r != '\t' && unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func isValidDocRevisionToken(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > docBriefHTTPMaxRevisionBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':') {
			return false
		}
	}
	return true
}

func isSafeDocRefHeader(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func writeDocBriefBadRequest(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeDocBriefInvalidRequest, errors.New(http.StatusText(http.StatusBadRequest)))
}

func writeDocBriefDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		apierr.Write(w, http.StatusRequestEntityTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
		return
	}
	writeDocBriefBadRequest(w)
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
