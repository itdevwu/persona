package httpauth_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Moved from hub/pairing_test.go (TestPairGraceDoesNotExtendExpiry) in F-6p (#34788).
func TestPairGraceDoesNotExtendExpiry(t *testing.T) {
	now := time.Now()
	used := now.Add(-httpauth.PairGrace)
	p := &db.PairToken{ExpiresAt: now.Add(time.Hour), UsedAt: &used}
	if !httpauth.PairExpires(p).Equal(now) {
		t.Fatal("redemption grace ignored")
	}
	p.ExpiresAt = now.Add(-time.Second)
	if !httpauth.PairExpires(p).Equal(p.ExpiresAt) {
		t.Fatal("grace extended original expiry")
	}
}
