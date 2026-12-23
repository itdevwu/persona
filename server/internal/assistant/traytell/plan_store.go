package traytell

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ErrHistory mirrors the manager's plan-history unavailable error.
var ErrHistory = errors.New("task plan execution history is unavailable")

// HistoryStore is the legacy full-history read contract retained by test and alternate stores.
type HistoryStore interface {
	TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error)
}

// Rows reads bounded history from a capable store and falls back to the legacy interface otherwise.
// A legacy window read must not prefilter by creation time: the caller's activity window can retain recently updated old plans.
func Rows(ctx context.Context, store any, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	history, ok := store.(HistoryStore)
	if !ok {
		return nil, ErrHistory
	}
	if limit > 0 {
		if windowed, ok := store.(interface {
			TaskPlansMadeSinceWindow(context.Context, time.Time, int) ([]db.TaskPlanRow, error)
		}); ok {
			return windowed.TaskPlansMadeSinceWindow(ctx, since, limit)
		}
		return history.TaskPlansMadeSince(ctx, time.Time{})
	}
	return history.TaskPlansMadeSince(ctx, since)
}

// StartedForTodos reads every started plan binding any of todoIDs, using the batch store query when available,
// falling back to per-todo queries for narrow test stores and full history otherwise.
func StartedForTodos(ctx context.Context, store any, todoIDs []string) ([]db.TaskPlanRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	if batch, ok := store.(interface {
		StartedTaskPlansForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
	}); ok {
		return batch.StartedTaskPlansForTodos(ctx, todoIDs)
	}
	if single, ok := store.(interface {
		StartedTaskPlansForTodo(context.Context, string) ([]db.TaskPlanRow, error)
	}); ok {
		seen := make(map[string]bool)
		var out []db.TaskPlanRow
		for _, id := range todoIDs {
			rows, err := single.StartedTaskPlansForTodo(ctx, id)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if !seen[row.ID] {
					seen[row.ID] = true
					out = append(out, row)
				}
			}
		}
		return out, nil
	}
	return Rows(ctx, store, time.Time{}, 0)
}
