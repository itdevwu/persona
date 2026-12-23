package dispatchcontrol

import (
	"context"
	"time"

	r "github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReworkAcceptedVerdict is the accepted review verdict the quality reader
// reconstructs for reviews that predate the current reopen cycle.
const ReworkAcceptedVerdict = "accepted"

// reworkKindExternalInput is the rework attribution for extra requirements the
// owner added, which is not a quality failure and must not move the model up.
const reworkKindExternalInput = "external_input"

// KeepReworkRounds counts the rework rounds that may move a continuation to a
// stronger tier candidate: rework reviews in the current reopen cycle whose
// kind is not external_input (the owner's added requirements are not a defect),
// stopping at a prior acceptance (except an owner user_check) or cancellation.
// It is the cycle/kind-aware replacement for reading Supervision.Round, which
// accumulates every rework across the task's whole history.
func KeepReworkRounds(reopenedAt *time.Time, n int, read func(i int) (at time.Time, verdict, kind string, userCheck bool)) int {
	count := 0
	for i := n - 1; i >= 0; i-- {
		at, verdict, kind, userCheck := read(i)
		if reopenedAt != nil && at.Before(*reopenedAt) {
			break
		}
		if (verdict == ReworkAcceptedVerdict && !userCheck) || verdict == "cancelled" {
			break
		}
		if verdict == "rework" && kind != reworkKindExternalInput {
			count++
		}
	}
	return count
}

// LadderHistory projects the review ledger onto the verdict/kind slices the
// escalation ladder reads. Reviews that predate the current reopen cycle are
// folded to an accepted verdict, the same boundary Quality() uses, so a reopened
// task never carries its previous cycle's reworks into the new ladder window.
func LadderHistory(read func(int) ReworkReview, n int, reopenedAt *time.Time) (verdicts, kinds []string) {
	verdicts, kinds = make([]string, n), make([]string, n)
	for i := 0; i < n; i++ {
		rv := read(i)
		if reopenedAt != nil && rv.at.Before(*reopenedAt) {
			verdicts[i], kinds[i] = ReworkAcceptedVerdict, ""
			continue
		}
		verdicts[i], kinds[i] = rv.verdict, LadderKind(rv)
	}
	return verdicts, kinds
}

// ReworkReview is the dispatch-relevant projection of one supervision review.
type ReworkReview struct {
	verdict       string
	reworkKind    string
	qualityDefect bool
	round         int
	at            time.Time
	checks        []assistantwire.ReviewCheck
}

// NewReworkReview builds one supervision-review projection from root facts.
func NewReworkReview(verdict, reworkKind string, qualityDefect bool, round int, at time.Time, checks []assistantwire.ReviewCheck) ReworkReview {
	return ReworkReview{verdict: verdict, reworkKind: reworkKind, qualityDefect: qualityDefect, round: round, at: at, checks: checks}
}

// ReworkEscalate runs the original supervisor rework path: the shadow quality
// observation, then the opt-in escalation ladder, labeling the context for
// the ordinary send when the ladder does not handle delivery. It returns the
// ladder action taken (for the receipt note), whether it handled delivery or an
// owner handoff, and the context for a fallback ordinary send. It is the
// component home of the root Service.reworkEscalate orchestration; the host
// supplies the ladder dependencies and the root review projection.
func ReworkEscalate(
	ctx context.Context,
	store any,
	deps r.Deps,
	id, project string,
	reopenedAt *time.Time,
	n int,
	read func(int) ReworkReview,
	kind, text string,
	publishSamples bool,
	logf func(string, ...any),
) (action string, done bool, retryCtx context.Context) {
	var samples any
	if publishSamples {
		samples = store
	}
	ctx, _, observeErr := Quality(ctx, samples, id, project, n, func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		rv := read(i)
		if reopenedAt != nil && rv.at.Before(*reopenedAt) {
			return ReworkAcceptedVerdict, "", 0, *reopenedAt, nil
		}
		return rv.verdict, LadderKind(rv), rv.round, rv.at, rv.checks
	})
	if observeErr != nil {
		logf("dispatch review observation unavailable: %T", observeErr)
	}
	cfg, err := r.Load(ctx, asSettingStore(store))
	if err != nil || !cfg.Enabled() {
		return "", false, ctx
	}
	vs, ks := LadderHistory(read, n, reopenedAt)
	action, done, err = r.NewBridge(deps).Run(ctx, cfg, id, "", kind, text, vs, ks)
	if err != nil {
		logf("task %s: rework escalation fell back to ordinary send: %v", id, err)
	}
	return action, done, RetryContext(ctx, store, id, action, err)
}

// LadderKind maps a review's rework attribution to the ladder kind vocabulary.
func LadderKind(rv ReworkReview) string {
	return r.LadderKind(rv.reworkKind, rv.qualityDefect)
}

func asSettingStore(store any) r.SettingStore {
	st, _ := store.(r.SettingStore)
	return st
}
