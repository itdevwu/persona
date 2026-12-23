package sessionauth_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
)

func TestPageRoutineStartBookResolvePreconditions(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	t.Run("attested_matching_pending_binds_session", func(t *testing.T) {
		var book sessionauth.PageRoutineStartBook
		startedID := book.Begin("node-a", "rt_page_1", "pg_1", "run-1", "", now, now)
		got, found, expired, ambiguous := book.Resolve("node-a", "sess-1", "rt_page_1", true, 1, now)
		if !found || expired || ambiguous || got == nil || got.ID() != startedID || got.Routine() != "rt_page_1" || got.Page() != "pg_1" {
			t.Fatalf("Resolve = (%+v, found=%v, expired=%v, ambiguous=%v)", got, found, expired, ambiguous)
		}
		if bound, ok := book.Bound("node-a", "sess-1", now); !ok || bound == nil || bound.ID() != startedID {
			t.Fatalf("Bound = (%+v, %v), want id %q", bound, ok, startedID)
		}
	})

	t.Run("attested_non_empty_without_matching_pending_fails_closed", func(t *testing.T) {
		var book sessionauth.PageRoutineStartBook
		got, found, expired, ambiguous := book.Resolve("node-a", "sess-1", "rt_unknown", true, 0, now)
		if found || expired || !ambiguous || got != nil {
			t.Fatalf("Resolve = (%+v, found=%v, expired=%v, ambiguous=%v), want ambiguous=true", got, found, expired, ambiguous)
		}
	})

	t.Run("attested_empty_routine_is_not_ambiguous_even_with_pending_page_start", func(t *testing.T) {
		var book sessionauth.PageRoutineStartBook
		book.Begin("node-a", "rt_page_1", "pg_1", "run-1", "", now, now)
		got, found, expired, ambiguous := book.Resolve("node-a", "sess-ordinary", "", true, 1, now)
		if found || expired || ambiguous || got != nil {
			t.Fatalf("Resolve = (%+v, found=%v, expired=%v, ambiguous=%v), want (nil, false, false, false)", got, found, expired, ambiguous)
		}
	})

	t.Run("unattested_fallback_requires_single_candidate_and_single_start", func(t *testing.T) {
		var book sessionauth.PageRoutineStartBook
		book.Begin("node-a", "rt_page_1", "pg_1", "run-1", "", now, now)

		// Concurrent starts on the same machine remain ambiguous without attestation.
		got, found, _, ambiguous := book.Resolve("node-a", "sess-legacy", "", false, 2, now)
		if found || !ambiguous || got != nil {
			t.Fatalf("Resolve(startCount=2) = (%+v, found=%v, ambiguous=%v), want ambiguous=true", got, found, ambiguous)
		}

		// Exactly one start and one candidate binds cleanly.
		got, found, expired, ambiguous := book.Resolve("node-a", "sess-legacy", "", false, 1, now)
		if !found || expired || ambiguous || got == nil || got.Routine() != "rt_page_1" {
			t.Fatalf("Resolve(startCount=1) = (%+v, found=%v, expired=%v, ambiguous=%v)", got, found, expired, ambiguous)
		}
	})
}
