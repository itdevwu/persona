package healthhost

import (
	"context"
	"errors"
	"testing"
)

type fakeAuthority struct {
	state string
	epoch int64
	err   error
}

func (f fakeAuthority) HealthAuthorityState(context.Context) (string, int64, error) {
	return f.state, f.epoch, f.err
}
func (f fakeAuthority) EnableHealthAuthority(context.Context) error       { return nil }
func (f fakeAuthority) CheckHealthAuthorityStartup(context.Context) error { return nil }
func (f fakeAuthority) CloseHealthAdmission()                             {}

func TestLegacyWritesAllowed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		a    Authority
		want bool
		err  bool
	}{
		{"legacy", fakeAuthority{state: AuthorityLegacy, epoch: 1}, true, false},
		{"frozen", fakeAuthority{state: AuthorityFrozen, epoch: 2}, false, false},
		{"claimed", fakeAuthority{state: AuthorityClaimed, epoch: 3}, false, false},
		{"read error", fakeAuthority{err: errors.New("database unavailable")}, false, true},
		{"nil store", nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LegacyWritesAllowed(ctx, tc.a)
			if got != tc.want || (err != nil) != tc.err {
				t.Fatalf("LegacyWritesAllowed = %v, %v; want %v, error=%v", got, err, tc.want, tc.err)
			}
		})
	}
}
