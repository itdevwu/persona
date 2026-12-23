package todolist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// CachedPipelines takes one snapshot of the immutable documents under the caller's book lock.
func CachedPipelines(book map[string]*assistantwire.RolePipeline, ids []string) (map[string]*assistantwire.RolePipeline, []string) {
	loaded := make(map[string]*assistantwire.RolePipeline, len(ids))
	var missing []string
	for _, id := range ids {
		if _, seen := loaded[id]; id != "" && !seen {
			loaded[id] = book[id]
			if loaded[id] == nil {
				missing = append(missing, id)
			}
		}
	}
	return loaded, missing
}

// ReadPipelines validates the entire response before a list read can populate
// the cache or start timers. Only missing records count as absent pipelines.
func ReadPipelines(ctx context.Context, store rolepipeline.PipelineStore, ids []string) (map[string]*assistantwire.RolePipeline, error) {
	if store == nil || len(ids) == 0 {
		return nil, nil
	}
	var rows []*db.TodoRolePipelineRow
	if batch, ok := store.(rolepipeline.PipelineBatchStore); ok {
		var err error
		rows, err = batch.TodoRolePipelines(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("read todo pipelines: %w", err)
		}
	} else {
		for _, id := range ids {
			row, err := store.TodoRolePipeline(ctx, id)
			if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read pipeline for todo %s: %w", id, err)
			}
			rows = append(rows, row)
		}
	}
	loaded := make(map[string]*assistantwire.RolePipeline, len(rows))
	for _, row := range rows {
		if row == nil || row.TodoID == "" {
			return nil, errors.New("read todo pipelines: missing row identity")
		}
		var p assistantwire.RolePipeline
		if err := json.Unmarshal(row.Pipeline, &p); err != nil {
			return nil, fmt.Errorf("decode pipeline for todo %s: %w", row.TodoID, err)
		}
		if string(p.TodoID) != row.TodoID {
			return nil, fmt.Errorf("decode pipeline for todo %s: invalid todo identity", row.TodoID)
		}
		p.Revision = row.Revision
		loaded[row.TodoID] = &p
	}
	return loaded, ctx.Err()
}

// PipelineSummary shares the task projection's clock and session snapshot.
// A released run may still carry a parked card, but cannot speak for the stage.
func PipelineSummary(p *assistantwire.RolePipeline, task rolepipeline.TaskFacts, agents []projection.Agent, sessions map[[2]string]proto.Session, now time.Time) *assistantwire.RolePipelineSummary {
	var active []proto.Session
	if rolepipeline.ObservesLive(p) || p.State == assistantwire.RolePipelineNeedsUser {
		for _, a := range agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			if c, ok := sessions[[2]string{a.MachineID, a.SessionID}]; ok {
				active = append(active, c)
			}
		}
	}
	return rolepipeline.SummaryWithFacts(p, active, now, task)
}
