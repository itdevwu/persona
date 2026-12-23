package assistantwire

import (
	"context"
	"time"
)

// Host-owned Health history (#38977). These routes do not mount or execute the Health module. The Manager selects the
// source from persisted health authority: the legacy tables before CLAIMED, then the claimed stable RecordStore space,
// so reading keeps working while the module is off, omitted from the build, uninstalled or retained.
// The paths are deliberately separate for each record family: only the sample routes may carry the archive read
// scope, and a caller must not be able to change the dataset behind one scoped pattern.
const (
	RouteHealthHistoryIntake         = "GET /api/v1/assistant/health/history/intake"
	RouteHealthHistoryIntakeExport   = "GET /api/v1/assistant/health/history/intake/export"
	RouteHealthHistoryStrength       = "GET /api/v1/assistant/health/history/strength"
	RouteHealthHistoryStrengthExport = "GET /api/v1/assistant/health/history/strength/export"
	RouteHealthHistorySamples        = "GET /api/v1/assistant/health/history/samples"
	RouteHealthHistorySamplesExport  = "GET /api/v1/assistant/health/history/samples/export"
)

func init() {
	Routes = append(Routes,
		RouteHealthHistoryIntake,
		RouteHealthHistoryIntakeExport,
		RouteHealthHistoryStrength,
		RouteHealthHistoryStrengthExport,
		RouteHealthHistorySamples,
		RouteHealthHistorySamplesExport,
	)
}

// HealthStrengthHistoryRow is one confirmed strength set or its undo tombstone. The existing StrengthSet carries
// the set's identifiers and timestamps; exercise name and the workout window are joined from the same legacy tables
// so an export remains readable without the module's exercise catalog.
type HealthStrengthHistoryRow struct {
	StrengthSet
	ExerciseName string    `json:"exercise_name"`
	WorkoutStart time.Time `json:"workout_start,omitzero"`
	WorkoutEnd   time.Time `json:"workout_end,omitzero"`
}

// HealthHistorySource is one authority-fixed snapshot of Manager-owned Health history. The Manager opens it once per
// request or export; Close ends its read transaction. Implementations never invoke the extension runtime.
type HealthHistorySource interface {
	HealthIntakeChanges(context.Context, int64, int) ([]HealthIntakeRow, error)
	HealthStrengthHistory(context.Context, int64, int) ([]HealthStrengthHistoryRow, error)
	HealthArchiveChanges(context.Context, HealthArchiveSeq, int, []HealthArchiveSampleType) (HealthArchiveChanges, error)
	Close() error
}
