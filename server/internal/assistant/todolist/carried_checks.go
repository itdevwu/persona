package todolist

import "slices"

// CarryChecks is what a legacy checklist still needs of the reviews a list row leaves out: it reads the last check for
// each criterion across all reviews (#22450). checksOf gives the checks of review i of n, the oldest first; those of the
// last review and of kept stay with their own review.
func CarryChecks[C any](n, kept int, checksOf func(i int) []C, criterion func(C) string) []C {
	seen := make(map[string]bool)
	var carried []C
	for i := n - 1; i >= 0; i-- {
		for _, c := range slices.Backward(checksOf(i)) {
			if seen[criterion(c)] {
				continue
			}
			seen[criterion(c)] = true
			if i != n-1 && i != kept {
				carried = append(carried, c)
			}
		}
	}
	slices.Reverse(carried)
	return carried
}
