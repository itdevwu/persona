package attachments

import (
	"slices"
	"testing"
)

func TestCleanAttachmentsAcceptsOnlyAbsoluteRemotePaths(t *testing.T) {
	valid := []string{
		"/tmp/photo.jpg", `C:\Users\example\AppData\Local\Temp\photo-20261203-003848.jpg`,
		"E:/uploads/photo.jpg", `\\server\share\photo.jpg`, `\\server\share`, "~/a.jpg", `~\b.jpg`,
	}
	if got, err := Clean(valid); err != nil || !slices.Equal(got, valid) {
		t.Fatalf("Clean = %q, %v", got, err)
	}
	for _, bad := range []string{
		"", " \t ", "photo.jpg", "../photo.jpg", "C:photo.jpg", "C:", `\photo.jpg`, `C:\`, `\\server`,
		`\\server\\share\photo.jpg`, `\\?\C:\Temp\photo.jpg`, `\\.\share\photo.jpg`,
		"\nC:/photo.jpg", "C:/bad\rphoto.jpg", "C:/bad\x00photo.jpg", "C:/photo.jpg\r",
		`C:\uploads\..\photo.jpg`, `C:/uploads/../photo.jpg`, `\\server\share\..\photo.jpg`,
		`C:\uploads\.. \photo.jpg`, `~\uploads\..\photo.jpg`,
	} {
		if _, err := Clean([]string{bad}); err == nil {
			t.Errorf("Clean accepted %q", bad)
		}
	}
}
