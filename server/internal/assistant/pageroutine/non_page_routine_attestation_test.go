package pageroutine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
)

type failingOriginHost struct {
	*startingHost
	originErr error
}

func (h *failingOriginHost) SessionOrigin(ctx context.Context, machine, session string) (string, string, string, bool, error) {
	if h.originErr != nil {
		return "", "", "", false, h.originErr
	}
	return h.startingHost.SessionOrigin(ctx, machine, session)
}

func newAttestationScheduleFixture(t *testing.T, tasks []schedule.Task) (*Component, *startingHost, *platformtest.MemStore) {
	t.Helper()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(context.Background(), schedule.TasksKey, tasks); err != nil {
		t.Fatalf("seed tasks: %v", err)
	}
	_, fake := newFake(t)
	sh := &startingHost{
		fakeHost: fake,
		starts:   &sessionauth.PageRoutineStartBook{},
		sched:    schedule.New(grantTestScheduleHost{scheduleOn: scheduleOn{st: st}}),
	}
	return New(sh), sh, st
}

func TestNonPageRoutineNewSessionAttestationIsAllowed(t *testing.T) {
	tasks := []schedule.Task{
		{ID: "rt_regular_brief", Title: "Regular brief", Enabled: true},
		{ID: "rt_dashboard", Title: "Dashboard refresh", PageID: "pg_dash_1", Enabled: true},
	}

	t.Run("non_page_routine_with_other_page_task_in_schedule", func(t *testing.T) {
		c, _, _ := newAttestationScheduleFixture(t, tasks)
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_regular_brief")

		id, pageID, ok, err := c.Of(ctx, "node-a", "sess-new-1")
		if err != nil || ok || id != "" || pageID != "" {
			t.Fatalf("Of = (%q, %q, %v, %v), want (\"\", \"\", false, nil)", id, pageID, ok, err)
		}
		if c.IsConversation(ctx, "node-a", "sess-new-1") {
			t.Fatal("IsConversation = true for non-page routine, want false")
		}
	})

	t.Run("non_page_routine_with_concurrent_pending_page_routine_on_same_machine", func(t *testing.T) {
		c, sh, _ := newAttestationScheduleFixture(t, tasks)
		now := time.Now().UTC()
		pendingID := sh.starts.Begin("node-a", "rt_dashboard", "pg_dash_1", "run-1", "", now, now)
		if pendingID == "" {
			t.Fatal("expected pending page routine start")
		}

		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_regular_brief")
		id, pageID, ok, err := c.Of(ctx, "node-a", "sess-regular-2")
		if err != nil || ok || id != "" || pageID != "" {
			t.Fatalf("Of = (%q, %q, %v, %v), want (\"\", \"\", false, nil)", id, pageID, ok, err)
		}
		if c.IsConversation(ctx, "node-a", "sess-regular-2") {
			t.Fatal("IsConversation = true for non-page routine alongside pending page start, want false")
		}
		// Ensure the concurrent pending page-routine slot was not consumed or bound to the non-page session.
		if _, bound := sh.starts.Bound("node-a", "sess-regular-2", now); bound {
			t.Fatal("non-page routine borrowed pending page-routine slot")
		}
		pageCtx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_dashboard")
		gotID, gotPage, gotOK, gotErr := c.Of(pageCtx, "node-a", "sess-page-1")
		if gotErr != nil || !gotOK || gotID != "rt_dashboard" || gotPage != "pg_dash_1" {
			t.Fatalf("pending page routine resolution = (%q, %q, %v, %v), want (rt_dashboard, pg_dash_1, true, nil)", gotID, gotPage, gotOK, gotErr)
		}
	})

	t.Run("page_bound_routine_without_pending_still_fails_closed", func(t *testing.T) {
		c, _, _ := newAttestationScheduleFixture(t, tasks)
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_dashboard")

		_, _, ok, err := c.Of(ctx, "node-a", "sess-page-unregistered")
		var authErr *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &authErr) || authErr.Reason() != "ambiguous_start" {
			t.Fatalf("Of = (ok=%v, err=%v), want ambiguous_start", ok, err)
		}
		if !c.IsConversation(ctx, "node-a", "sess-page-unregistered") {
			t.Fatal("IsConversation = false on ambiguous_start, want fail-closed true")
		}
	})

	t.Run("forged_or_unknown_routine_id_still_fails_closed", func(t *testing.T) {
		c, _, _ := newAttestationScheduleFixture(t, tasks)
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_forged_unknown")

		_, _, ok, err := c.Of(ctx, "node-a", "sess-forged")
		var authErr *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &authErr) || authErr.Reason() != "ambiguous_start" {
			t.Fatalf("Of = (ok=%v, err=%v), want ambiguous_start", ok, err)
		}
		if !c.IsConversation(ctx, "node-a", "sess-forged") {
			t.Fatal("IsConversation = false on forged routine ID, want fail-closed true")
		}
	})

	t.Run("peek_schedule_error_fails_closed_even_for_attested_routine", func(t *testing.T) {
		c, _, st := newAttestationScheduleFixture(t, tasks)
		st.FailKey(schedule.TasksKey, errors.New("db offline"))
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_regular_brief")

		_, _, ok, err := c.Of(ctx, "node-a", "sess-new-3")
		var authErr *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &authErr) || authErr.Reason() != "identity_read" {
			t.Fatalf("Of = (ok=%v, err=%v), want identity_read", ok, err)
		}
	})

	t.Run("session_origin_error_fails_closed_even_for_attested_non_page_routine", func(t *testing.T) {
		_, sh, _ := newAttestationScheduleFixture(t, tasks)
		c := New(&failingOriginHost{startingHost: sh, originErr: errors.New("origin store unavailable")})
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_regular_brief")

		_, _, ok, err := c.Of(ctx, "node-a", "sess-new-4")
		var authErr *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &authErr) || authErr.Reason() != "identity_read" {
			t.Fatalf("Of = (ok=%v, err=%v), want identity_read", ok, err)
		}
	})

	t.Run("bound_pending_page_session_rejects_mismatched_non_page_attestation", func(t *testing.T) {
		c, sh, _ := newAttestationScheduleFixture(t, tasks)
		now := time.Now().UTC()
		sh.starts.Begin("node-a", "rt_dashboard", "pg_dash_1", "run-1", "", now, now)
		if _, found, _, ambiguous := sh.starts.Resolve("node-a", "sess-bound-page", "rt_dashboard", true, 1, now); !found || ambiguous {
			t.Fatalf("failed to bind pending page start: found=%v ambiguous=%v", found, ambiguous)
		}
		ctx := sessionauth.WithPageRoutineAttestation(context.Background(), true, "rt_regular_brief")

		_, _, ok, err := c.Of(ctx, "node-a", "sess-bound-page")
		var authErr *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &authErr) || authErr.Reason() != "attestation_mismatch" {
			t.Fatalf("Of = (ok=%v, err=%v), want attestation_mismatch", ok, err)
		}
	})
}
