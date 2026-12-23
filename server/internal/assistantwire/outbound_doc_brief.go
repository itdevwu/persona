package assistantwire

import "github.com/nwverse/persona/server/internal/connectorwire"

// RouteOutboundDocBrief prepares an optional controlled document draft or Decision Brief
// and optionally verifies read-back integrity while keeping the raw body byte-identical when
// disabled, shadowed, ineligible, or rejected.
const RouteOutboundDocBrief = "POST /api/v1/assistant/outbound/doc-brief"

// Closed error codes for RouteOutboundDocBrief.
const (
	CodeDocBriefInvalidRequest   = "doc_brief_invalid_request"
	CodeDocBriefRevisionConflict = "doc_brief_revision_conflict"
)

func init() { Routes = append(Routes, RouteOutboundDocBrief) }

// OutboundDocRefID is the strongly typed identifier of a grounded reference inside OutboundDocIntent.
type OutboundDocRefID string

func (id OutboundDocRefID) String() string { return string(id) }

// OutboundDocIntentPurpose is the closed communication intent purpose on OutboundDocIntent.
type OutboundDocIntentPurpose string

const (
	OutboundDocIntentPurposeInform  OutboundDocIntentPurpose = "inform"
	OutboundDocIntentPurposeAsk     OutboundDocIntentPurpose = "ask"
	OutboundDocIntentPurposeReview  OutboundDocIntentPurpose = "review"
	OutboundDocIntentPurposeSignoff OutboundDocIntentPurpose = "signoff"
	OutboundDocIntentPurposeHandoff OutboundDocIntentPurpose = "handoff"
)

func (p OutboundDocIntentPurpose) String() string { return string(p) }

func (p OutboundDocIntentPurpose) Valid() bool {
	switch p {
	case OutboundDocIntentPurposeInform,
		OutboundDocIntentPurposeAsk,
		OutboundDocIntentPurposeReview,
		OutboundDocIntentPurposeSignoff,
		OutboundDocIntentPurposeHandoff:
		return true
	default:
		return false
	}
}

// DocReadbackFormat selects the remote document read-back format verified by voicelint.VerifyReadback.
type DocReadbackFormat string

const (
	DocReadbackFormatMarkdown DocReadbackFormat = "markdown"
	DocReadbackFormatXML      DocReadbackFormat = "xml"
)

func (f DocReadbackFormat) String() string { return string(f) }

func (f DocReadbackFormat) Valid() bool {
	return f == DocReadbackFormatMarkdown || f == DocReadbackFormatXML
}

// DocReadbackVerdictStatus is the closed verdict state of a block-level read-back integrity check.
type DocReadbackVerdictStatus string

const (
	DocReadbackStatusNotRun DocReadbackVerdictStatus = "not_run"
	DocReadbackStatusPassed DocReadbackVerdictStatus = "passed"
	DocReadbackStatusWarned DocReadbackVerdictStatus = "warned"
	DocReadbackStatusError  DocReadbackVerdictStatus = "error"
)

func (s DocReadbackVerdictStatus) String() string { return string(s) }

func (s DocReadbackVerdictStatus) Valid() bool {
	switch s {
	case DocReadbackStatusNotRun,
		DocReadbackStatusPassed,
		DocReadbackStatusWarned,
		DocReadbackStatusError:
		return true
	default:
		return false
	}
}

// DocReadbackWarningCode enumerates the six closed anonymous read-back warning codes.
type DocReadbackWarningCode string

const (
	DocReadbackWarningUnexpectedStrikethrough DocReadbackWarningCode = "UNEXPECTED_STRIKETHROUGH"
	DocReadbackWarningMissingURL              DocReadbackWarningCode = "MISSING_URL"
	DocReadbackWarningMissingHeading          DocReadbackWarningCode = "MISSING_HEADING"
	DocReadbackWarningMissingCodeBlock        DocReadbackWarningCode = "MISSING_CODE_BLOCK"
	DocReadbackWarningListItemDrop            DocReadbackWarningCode = "LIST_ITEM_DROP"
	DocReadbackWarningMissingNegationAnchor   DocReadbackWarningCode = "MISSING_NEGATION_ANCHOR"
)

func (c DocReadbackWarningCode) String() string { return string(c) }

func (c DocReadbackWarningCode) Valid() bool {
	switch c {
	case DocReadbackWarningUnexpectedStrikethrough,
		DocReadbackWarningMissingURL,
		DocReadbackWarningMissingHeading,
		DocReadbackWarningMissingCodeBlock,
		DocReadbackWarningListItemDrop,
		DocReadbackWarningMissingNegationAnchor:
		return true
	default:
		return false
	}
}

// OutboundDocIntentRef is one grounded reference inside OutboundDocIntent.
type OutboundDocIntentRef struct {
	ID               OutboundDocRefID `json:"id,omitempty"`
	Title            string           `json:"title,omitempty"`
	URL              string           `json:"url,omitempty"`
	MissingURLReason string           `json:"missing_url_reason,omitempty"`
}

// OutboundDocIntent carries first-class structured communication intent for controlled document composition.
type OutboundDocIntent struct {
	Purpose          OutboundDocIntentPurpose `json:"purpose,omitempty"`
	RequestedAction  string                   `json:"requested_action,omitempty"`
	DisclosableFacts []string                 `json:"disclosable_facts,omitempty"`
	Refs             []OutboundDocIntentRef   `json:"refs,omitempty"`
	DecisionEvidence string                   `json:"decision_evidence,omitempty"`
	AudienceHint     string                   `json:"audience_hint,omitempty"`
}

// DocReadbackWarning is an anonymous structural integrity warning from written-block read-back verification.
type DocReadbackWarning struct {
	Code   DocReadbackWarningCode `json:"code"`
	Count  int                    `json:"count,omitempty"`
	Detail string                 `json:"detail,omitempty"`
}

// DocReadbackVerdict summarizes anonymous block-level read-back verification.
type DocReadbackVerdict struct {
	Status   DocReadbackVerdictStatus `json:"status"`
	OK       bool                     `json:"ok"`
	Warnings []DocReadbackWarning     `json:"warnings,omitempty"`
}

// OutboundDocBriefRequest is the wire payload for POST /api/v1/assistant/outbound/doc-brief.
type OutboundDocBriefRequest struct {
	Title            string                        `json:"title,omitempty"`
	RawBody          string                        `json:"raw_body,omitempty"`
	Purpose          string                        `json:"purpose,omitempty"`
	Operation        string                        `json:"operation,omitempty"`
	AudienceRegister string                        `json:"audience_register,omitempty"`
	DocKey           string                        `json:"doc_key,omitempty"`
	ChatTitle        string                        `json:"chat_title,omitempty"`
	Ask              string                        `json:"ask,omitempty"`
	Verbatim         bool                          `json:"verbatim,omitempty"`
	UserEdited       bool                          `json:"user_edited,omitempty"`
	Intent           *OutboundDocIntent            `json:"intent,omitempty"`
	BaseRevision     string                        `json:"base_revision,omitempty"`
	CurrentRevision  string                        `json:"current_revision,omitempty"`
	WrittenContent   string                        `json:"written_content,omitempty"`
	ReadbackFormat   DocReadbackFormat             `json:"readback_format,omitempty"`
	ActionID         connectorwire.OutboundEventID `json:"action_id,omitempty"`
}

// OutboundDocBriefResponse is the wire response for POST /api/v1/assistant/outbound/doc-brief.
type OutboundDocBriefResponse struct {
	FinalDoc         string                        `json:"final_doc"`
	Applied          bool                          `json:"applied"`
	Mode             string                        `json:"mode"`
	RawBodySHA256    string                        `json:"raw_body_sha256"`
	FinalDocSHA256   string                        `json:"final_doc_sha256"`
	AudienceRegister string                        `json:"audience_register"`
	Reason           string                        `json:"reason"`
	Outcome          string                        `json:"outcome"`
	ActionID         connectorwire.OutboundEventID `json:"action_id,omitempty"`
	PreSendWarnings  []string                      `json:"pre_send_warnings,omitempty"`
	ReadbackVerdict  *DocReadbackVerdict           `json:"readback_verdict,omitempty"`
}
