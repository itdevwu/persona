package projection

import (
	"maps"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectionNestedWaitMatchesListDetailAndPush(t *testing.T) {
	list := []Facts{
		{ID: "root", Canonical: idleRecord()},
		{ID: "child", PartOf: "root", Canonical: idleRecord()},
		{ID: "leaf", PartOf: "child", Canonical: idleRecord(), ActiveBlockers: []assistantwire.TodoActiveBlocker{{ID: "edge", TargetRef: "Approval", State: assistantwire.TodoBlockerStateActive}}},
		{ID: "sibling", PartOf: "root", Canonical: idleRecord()},
		{ID: "other", Canonical: idleRecord()},
	}
	parents := map[string]string{"child": "root", "leaf": "child", "sibling": "root"}
	children := map[string]map[string]struct{}{"root": {"child": {}, "sibling": {}}, "child": {"leaf": {}}}
	parent := func(id string) string { return parents[id] }
	full := Views(list, testNow)
	if full[0].Section != assistantwire.TodoListSectionWaiting {
		t.Fatalf("full list: %+v", full[0])
	}
	for name, ids := range map[string]map[string]bool{
		"detail":       StepSubtree(map[string]bool{"root": true}, children),
		"root recheck": RecheckRows(map[string]bool{"root": true}, children, parent),
		"leaf recheck": RecheckRows(map[string]bool{"leaf": true}, children, parent),
	} {
		var rows []Facts
		for _, f := range list {
			if ids[f.ID] {
				rows = append(rows, f)
			}
		}
		if !maps.Equal(ids, map[string]bool{"root": true, "child": true, "leaf": true, "sibling": true}) || Views(rows, testNow)[0].Section != full[0].Section {
			t.Errorf("%s: %v", name, ids)
		}
	}
	if ids := StepSubtree(map[string]bool{"child": true}, children); ids["sibling"] || !ids["leaf"] {
		t.Errorf("detail included siblings or missed leaf: %v", ids)
	}
}

func TestProjectionRecheckBoundsDepthAndCycles(t *testing.T) {
	children := map[string]map[string]struct{}{}
	parents := map[string]string{}
	for i := 1; i <= 10; i++ {
		id, prev := strconv.Itoa(i), strconv.Itoa(i-1)
		children[prev] = map[string]struct{}{id: {}}
		parents[id] = prev
	}
	if ids := StepSubtree(map[string]bool{"0": true}, children); !ids["8"] || ids["9"] {
		t.Fatalf("depth: %v", ids)
	}
	parent := func(id string) string { return parents[id] }
	if ids := RecheckRows(map[string]bool{"10": true}, children, parent); !ids["2"] || ids["1"] {
		t.Fatalf("ancestors: %v", ids)
	}
	children["10"] = map[string]struct{}{"9": {}}
	parents["9"] = "10"
	if ids := RecheckRows(map[string]bool{"10": true}, children, parent); len(ids) != 2 {
		t.Fatalf("cycle: %v", ids)
	}
}
