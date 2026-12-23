package schedule

import "testing"

type taskSpaceGate struct {
	spaceDisabled    bool
	workoutsDisabled bool
}

func (g taskSpaceGate) SpaceDisabled(string) bool    { return g.spaceDisabled }
func (g taskSpaceGate) HealthWorkoutsDisabled() bool { return g.workoutsDisabled }

func TestTaskSpaceDisabledSeparatesOrdinaryHealthRoutinesFromWorkoutReports(t *testing.T) {
	host := taskSpaceGate{workoutsDisabled: true}
	ordinary := Task{Space: "health"}
	workout := Task{Space: "health", WorkoutID: "workout-1"}

	if taskSpaceDisabled(host, ordinary) {
		t.Fatal("ordinary Health task inherited the legacy workout gate")
	}
	if !taskSpaceDisabled(host, workout) {
		t.Fatal("workout report was admitted without its legacy module")
	}
	host.spaceDisabled = true
	if !taskSpaceDisabled(host, ordinary) || !taskSpaceDisabled(host, workout) {
		t.Fatal("disabled Health feature did not block both task kinds")
	}
}
