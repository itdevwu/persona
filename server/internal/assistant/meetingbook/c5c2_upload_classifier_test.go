package meetingbook

import (
	"context"
	"errors"
	"testing"
)

type uploadSpaceFake struct {
	space    map[string]bool
	deleted  map[string]bool
	spaceErr error
}

func (f *uploadSpaceFake) SpaceRecordingForUpload(_ context.Context, id string) (bool, error) {
	return f.space[id], f.spaceErr
}

func (f *uploadSpaceFake) RecordingUploadDeleted(_ context.Context, id string) (bool, error) {
	return f.deleted[id], nil
}

func TestClassifyRecordingUploadOwnershipAndLegacyFields(t *testing.T) {
	const existing = "11111111-1111-4111-8111-111111111111"
	const fresh = "22222222-2222-4222-8222-222222222222"
	fake := &uploadSpaceFake{space: map[string]bool{existing: true}, deleted: map[string]bool{}}
	p := (&Ports{}).WithC5c2Assistant(fake)
	cases := []struct {
		name string
		id   string
		body string
		want int
	}{
		{"existing track wins without space", existing, `{"revision":3}`, UploadSpace},
		{"new space upload", fresh, `{"space":"work","revision":1}`, UploadSpace},
		{"empty space stays KB", fresh, `{"space":"","revision":1}`, UploadKB},
		{"null space stays KB", fresh, `{"space":null,"revision":1}`, UploadKB},
		{"attending session stays KB", fresh, `{"attending_session":{"machine_id":"m","session_id":"s"}}`, UploadKB},
		{"malformed attending shape stays KB", fresh, `{"attending_session":42}`, UploadKB},
		{"explicit private false stays KB", fresh, `{"private":false}`, UploadKB},
		{"private null stays KB", fresh, `{"private":null}`, UploadKB},
		{"ordinary KB upload", fresh, `{"revision":2,"kind":"meeting"}`, UploadKB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.ClassifyUpload(context.Background(), tc.id, []byte(tc.body))
			if err != nil || got != tc.want {
				t.Fatalf("owner = %v, err = %v; want %v", got, err, tc.want)
			}
		})
	}

	for _, tc := range []struct{ name, id, body, code string }{
		{"bad id", "new-id", `{}`, "bad_recording_id"},
		{"malformed JSON", fresh, `{`, "bad_recording_upload"},
		{"non-object", fresh, `[]`, "bad_recording_upload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.ClassifyUpload(context.Background(), tc.id, []byte(tc.body))
			status, code, ok := UploadClassificationStatus(err)
			if !ok || status != 400 || code != tc.code {
				t.Fatalf("error = %v (status %d code %q ok %v), want %s", err, status, code, ok, tc.code)
			}
		})
	}

	withoutAuthority := &Ports{}
	if _, err := withoutAuthority.ClassifyUpload(context.Background(), fresh, []byte(`{}`)); err == nil {
		t.Fatal("missing ownership authority must fail closed")
	}
	fake.spaceErr = errors.New("database unavailable")
	if _, err := p.ClassifyUpload(context.Background(), fresh, []byte(`{}`)); err == nil {
		t.Fatal("space read failure must not become a KB upload")
	}
}
