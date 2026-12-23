package clientop_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

func TestSendReceiptChecksWinnerAfterPreparation(t *testing.T) {
	var store clientoptest.SentMessages
	ctx := t.Context()
	if state, err := clientop.SendReceipt(ctx, &store, "id", "box", "chat", false); state != "" || err != nil {
		t.Fatalf("first read: %q, %v", state, err)
	}
	// A different target wins the global ID while the first send is preparing.
	if state, err := store.ClaimSend(ctx, "id", "box", "other"); state != "" || err != nil {
		t.Fatalf("competing claim: %q, %v", state, err)
	}
	if err := store.SettleSend(ctx, "id", db.SendStateDelivered); err != nil {
		t.Fatal(err)
	}
	if state, err := clientop.SendReceipt(ctx, &store, "id", "box", "chat", true); !errors.Is(err, clientop.ErrSendTarget) {
		t.Fatalf("lost claim replayed another target: %q, %v", state, err)
	}
	if state, err := clientop.SendReceipt(ctx, &store, "id", "box", "other", true); state != db.SendStateDelivered || err != nil {
		t.Fatalf("winner's receipt: %q, %v", state, err)
	}
}

func TestSendLogKeepsActivePreparationPastExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log clientop.SendLog
		f, _ := log.Join("id", "box", "chat", false)
		time.Sleep(11 * time.Minute)
		retry, first := log.Join("id", "box", "other", false)
		if first {
			t.Fatal("an active send lost its target binding")
		}
		if _, _, err := retry.Wait(t.Context(), "box", "other", false); !errors.Is(err, clientop.ErrSendTarget) {
			t.Fatalf("conflict: %v", err)
		}
		log.Finish("id", f, 200, nil, false)
	})
}

type claimOnlySendStore struct {
	state string
}

func (s *claimOnlySendStore) ClaimSend(_ context.Context, _, _, _ string) (string, error) {
	if s.state == "" {
		s.state = db.SendStateSending
		return "", nil
	}
	return s.state, nil
}

func TestSendReceiptSupportsClaimOnlyStores(t *testing.T) {
	store := &claimOnlySendStore{}
	ctx := t.Context()
	if state, err := clientop.SendReceipt(ctx, store, "id", "box", "chat", false); state != "" || err != nil {
		t.Fatalf("read without SendReader: %q, %v", state, err)
	}
	if state, err := clientop.SendReceipt(ctx, store, "id", "box", "chat", true); state != "" || err != nil {
		t.Fatalf("first claim without SendReader: %q, %v", state, err)
	}
	if state, err := clientop.SendReceipt(ctx, store, "id", "box", "chat", true); state != db.SendStateSending || err != nil {
		t.Fatalf("duplicate claim without SendReader: %q, %v", state, err)
	}
}
