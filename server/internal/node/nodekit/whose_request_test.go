package nodekit

import "testing"

// A request is a visitor's when it is found in one of their sessions, or names one, before anything else is asked; else
// the owner's when none of theirs is there, or when it is verified to be the owner's.
func TestWhoseRequest(t *testing.T) {
	for _, c := range []struct {
		name         string
		found, named []string
		here, owners bool
		session      string
		theirs       bool
	}{
		{name: "none there", named: []string{"made-up"}},
		{name: "found in theirs, naming the owner's", found: []string{"", "v1"}, named: []string{"owners"}, session: "v1", theirs: true},
		{name: "in theirs as well as the owner's", found: []string{"owners", "v1"}, here: true, owners: true, session: "v1", theirs: true},
		{name: "naming theirs", found: []string{"owners"}, named: []string{"v2"}, owners: true, session: "v2", theirs: true},
		{name: "verified beside theirs", found: []string{"owners"}, here: true, owners: true},
		{name: "by its word beside theirs", named: []string{"owners"}, here: true, theirs: true},
		{name: "naming nothing beside theirs", here: true, theirs: true},
	} {
		session, theirs := Request{
			Found: c.found, Named: c.named, Theirs: func(id string) bool { return id == "v1" || id == "v2" },
			Here: func() bool { return c.here },
			Owners: func() bool {
				if !c.here {
					t.Errorf("%s: the owner's was asked to be verified with none of a visitor's there", c.name)
				}
				return c.owners
			},
		}.Whose()
		if session != c.session || theirs != c.theirs {
			t.Errorf("%s: %q, a visitor's %v; want %q, %v", c.name, session, theirs, c.session, c.theirs)
		}
	}
}
