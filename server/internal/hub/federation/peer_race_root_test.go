package federation

import (
	"context"
	"errors"
	"testing"
)

func TestPeerRaceKeepsPriorCancellationCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("mesh stopped")
	cancel(cause)
	_, _, err := raceEndpoints(ctx, []string{"https://peer.example.test"}, func(context.Context, string) (int, error) {
		t.Fatal("started an already-cancelled dial")
		return 0, nil
	}, func(int) {})
	requireErrorIs(t, err, cause)
}

// requireErrorIs is the same assertion helper the root suite uses; kept here so the moved body is unchanged.
func requireErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}
