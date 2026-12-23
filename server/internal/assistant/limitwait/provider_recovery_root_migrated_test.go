package limitwait_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/proto"
)

// A transient failure with a retry-after time recovers at that time; user, terminal and request failures do not get a
// provider-recovery time even when their text carries one.
func TestProviderRecoveryEligibleRejectsUnrecoverableAndUserErrors(t *testing.T) {
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Minute)
	textWithRetryAfter := "API Error: 503 Service Unavailable (Retry-After: 1800)"
	if got, ok := limitwait.ProviderRecoveryAt(proto.Session{}, proto.Session{TurnError: textWithRetryAfter, TurnErrorKind: proto.TurnErrorTransient}, textWithRetryAfter, now, now); !ok || !got.Equal(future) {
		t.Fatalf("transient 503 = (%v, %v), want (%v, true)", got, ok, future)
	}
	for _, tc := range []struct {
		name string
		sess proto.Session
		text string
	}{
		{"user kind", proto.Session{TurnErrorKind: proto.TurnErrorUser}, textWithRetryAfter},
		{"unrecoverable kind", proto.Session{TurnErrorKind: proto.TurnErrorUnrecoverable}, textWithRetryAfter},
		{"no_output kind", proto.Session{TurnErrorKind: proto.TurnErrorNoOutput}, textWithRetryAfter},
		{"stopped kind", proto.Session{TurnErrorKind: proto.TurnErrorStopped}, textWithRetryAfter},
		{"400 bad request", proto.Session{}, "API Error: 400 invalid_request_error (Retry-After: 1800)"},
		{"401 unauthorized", proto.Session{}, "API Error: 401 authentication_error (Retry-After: 1800)"},
		{"403 forbidden", proto.Session{}, "API Error: 403 forbidden (Retry-After: 1800)"},
		{"user aborted", proto.Session{}, "Request was aborted by user (Retry-After: 1800)"},
		{"safety refusal", proto.Session{TurnErrorKind: proto.TurnErrorTransient}, "API Error: 500 The model's safeguards flagged this request. (Retry-After: 1800)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.sess
			raw.TurnError = tc.text
			r := future
			raw.TurnErrorResetsAt = &r
			if got, ok := limitwait.ProviderRecoveryAt(raw, raw, tc.text, now, now); ok || !strings.Contains(tc.text, "1800") {
				t.Fatalf("%s unexpectedly returned (%v, %v)", tc.name, got, ok)
			}
		})
	}
}
