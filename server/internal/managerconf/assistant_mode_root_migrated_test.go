package managerconf_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/managerconf"
)

// Moved from hub/setup_manager_test.go (TestFreshManagerMode) in F-6p (#34788).
func TestFreshManagerMode(t *testing.T) {
	for _, c := range []struct {
		in             string
		service, force bool
		want           string
	}{
		{`{}`, true, false, `{"assistant":{"mode":"service"}}`},
		{`{}`, false, false, `{}`},
		{`{"assistant":{"mode":"service","owner":"me"}}`, false, false, `{"assistant":{"mode":"service","owner":"me"}}`},
		{`{"assistant":{"mode":"child"}}`, true, false, `{"assistant":{"mode":"child"}}`},
		{`{"assistant":{"mode":"child"}}`, true, true, `{"assistant":{"mode":"service"}}`},
		{`{"assistant":{"external":true}}`, true, true, `{"assistant":{"external":true}}`},
	} {
		o, err := managerconf.ParseObject([]byte(c.in))
		if err != nil {
			t.Fatal(err)
		}
		if err := managerconf.SetFreshAssistantMode(o, c.service, c.force); err != nil {
			t.Fatal(err)
		}
		if got := string(o.Marshal()); got != c.want {
			t.Errorf("%s service=%v force=%v: %s, want %s", c.in, c.service, c.force, got, c.want)
		}
	}
}
