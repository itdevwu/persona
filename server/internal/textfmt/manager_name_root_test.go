package textfmt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// Names: control characters (C0 and C1) and bidirectional formatting characters are refused.
func TestManagerNameRefusesControlAndBidi(t *testing.T) {
	for _, bad := range []string{"a\x00b", "a\u0085b", "a‮b", "a⁦b", "a‏b", "a؜b"} {
		if _, err := textfmt.ValidateName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if n, err := textfmt.ValidateName(" 工作 Home "); err != nil || n != "工作 Home" {
		t.Fatalf("%q %v", n, err)
	}
}
