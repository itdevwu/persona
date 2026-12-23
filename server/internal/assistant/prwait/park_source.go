package prwait

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	parkSomeoneElse   = "someone_else"
	parkExternalEvent = "external_event"
)

var (
	prBareRef      = lazyre.New(`(?:^|[^\w/&#])#(\d+)\b`)
	legacyPRURLRef = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)\b`)
)

// ParkEvidence is the source-backed subset of a task review's park evidence used by PR matching.
type ParkEvidence struct {
	kind  string
	url   string
	ready bool
}

// NewParkEvidence records the evidence facts needed for PR matching.
func NewParkEvidence(kind, url string, ready bool) *ParkEvidence {
	return &ParkEvidence{kind: kind, url: url, ready: ready}
}

// ParkReview is the park facts needed to decide whether a terminal PR belongs to the wait.
type ParkReview struct {
	waitingOn          string
	reason             string
	evidence           *ParkEvidence
	automatic          bool
	independentPREvent bool
}

// NewParkReview records the wait's kind, legacy reason, typed evidence and subscription facts.
func NewParkReview(waitingOn, reason string, evidence *ParkEvidence, automatic, independentPREvent bool) *ParkReview {
	return &ParkReview{waitingOn: waitingOn, reason: reason, evidence: evidence, automatic: automatic, independentPREvent: independentPREvent}
}

// ParkWaitsOnPR uses the exact source of a typed review or an automatically admitted passive PR wait.
// Only legacy parks without evidence use prose or bare "#N"; manual external-event binding is separate.
func ParkWaitsOnPR(r *ParkReview, urls ...string) bool {
	if r == nil || r.waitingOn != parkExternalEvent && r.waitingOn != parkSomeoneElse {
		return false
	}
	if e := r.evidence; e != nil {
		if r.independentPREvent {
			return false
		}
		review := e.kind == "merge_review" && e.ready && r.waitingOn == parkSomeoneElse
		automatic := r.automatic && e.kind == parkExternalEvent && r.waitingOn == parkExternalEvent
		if !review && !automatic {
			return false
		}
		source := taskapp.PRObjectURL(e.url)
		if source == "" || githubPRURL.FindString(source) != source && !repository.OtherReviewLink(source) {
			return false
		}
		return slices.ContainsFunc(urls, func(u string) bool { return taskapp.NormalizePRURL(u) == source })
	}
	reason := strings.ToLower(r.reason)
	links, refs := legacyPRURLRef.FindAllStringSubmatch(reason, -1), prBareRef.FindAllStringSubmatch(reason, -1)
	for _, url := range urls {
		m := legacyPRURLRef.FindStringSubmatch(url)
		if m == nil {
			continue
		}
		for _, link := range links {
			if strings.EqualFold(link[1], m[1]) && link[2] == m[2] {
				return true
			}
		}
		for _, ref := range refs {
			if ref[1] == m[2] {
				return true
			}
		}
	}
	return false
}
