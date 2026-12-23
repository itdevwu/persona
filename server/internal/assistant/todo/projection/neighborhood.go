package projection

import (
	"maps"
	"slices"
)

// StepSubtree collects every step a canonical row can read. Start all roots
// together so overlapping subtrees and cycles visit each row only once.
func StepSubtree(roots map[string]bool, children map[string]map[string]struct{}) map[string]bool {
	ids := maps.Clone(roots)
	level := slices.Collect(maps.Keys(roots))
	for depth := 0; depth < maxNestedSteps && len(level) > 0; depth++ {
		var next []string
		for _, parent := range level {
			for child := range children[parent] {
				if !ids[child] {
					ids[child] = true
					next = append(next, child)
				}
			}
		}
		level = next
	}
	return ids
}

// RecheckRows includes affected ancestors and competing steps on other branches.
func RecheckRows(heads map[string]bool, children map[string]map[string]struct{}, parent func(string) string) map[string]bool {
	if len(heads) == 0 {
		return nil
	}
	roots := maps.Clone(heads)
	for id := range heads {
		p := id
		for depth := 0; depth < maxNestedSteps; depth++ {
			p = parent(p)
			if p == "" || p == id {
				break
			}
			roots[p] = true
		}
	}
	return StepSubtree(roots, children)
}
