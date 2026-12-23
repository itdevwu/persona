package traytell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// planKept is one plan's cached TrayPlan and optional JSON as last encoded, and the row it was decoded from.
type planKept struct {
	conversation, state  string
	createdAt, updatedAt time.Time
	tasks                [sha256.Size]byte
	raw                  []byte
	plan                 assistantwire.TrayPlan
	hasPlan              bool
}

// same says row is the row k was encoded from: the same columns, its times in the same location (their JSON writes
// the offset) and its tasks the same bytes.
func (k planKept) same(row db.TaskPlanRow) bool {
	return k.conversation == row.Conversation && k.state == row.State &&
		k.createdAt.Equal(row.CreatedAt) && k.createdAt.Location() == row.CreatedAt.Location() &&
		k.updatedAt.Equal(row.UpdatedAt) && k.updatedAt.Location() == row.UpdatedAt.Location() &&
		k.tasks == sha256.Sum256(row.Tasks)
}

// PlanMap loads the plans ids name directly into typed TrayPlan values without an in-process JSON round-trip.
// A row identical to t's last read reuses its cached TrayPlan, decoding Tasks only when the stored row changed.
func PlanMap(ctx context.Context, t *Teller, ids []string, load func(context.Context, []string) ([]db.TaskPlanRow, error)) map[string]assistantwire.TrayPlan {
	rows, err := load(ctx, ids)
	t.planMu.Lock()
	defer t.planMu.Unlock()
	if err != nil {
		return nil
	}
	kept := make(map[string]planKept, len(rows))
	out := make(map[string]assistantwire.TrayPlan, len(rows))
	for _, row := range rows {
		if k, ok := t.planRows[row.ID]; ok && k.hasPlan && k.same(row) {
			kept[row.ID] = k
			out[row.ID] = k.plan
			continue
		}
		var tasks []assistantwire.TrayPlanTask
		if len(row.Tasks) > 0 {
			_ = json.Unmarshal(row.Tasks, &tasks)
		}
		plan := assistantwire.TrayPlan{
			ID:           assistantwire.TrayPlanID(row.ID),
			Conversation: row.Conversation,
			State:        assistantwire.TrayPlanState(row.State),
			CreatedAt:    row.CreatedAt.Round(0),
			Tasks:        tasks,
		}
		kept[row.ID] = planKept{
			conversation: row.Conversation,
			state:        row.State,
			createdAt:    row.CreatedAt,
			updatedAt:    row.UpdatedAt,
			tasks:        sha256.Sum256(row.Tasks),
			plan:         plan,
			hasPlan:      true,
		}
		out[row.ID] = plan
	}
	t.planRows = kept
	return out
}

// PlansFrom projects an in-memory plan map directly into typed TrayPlan values without JSON serialization.
func PlansFrom[P any](plans map[string]P, project func(P) (assistantwire.TrayPlan, bool)) map[string]assistantwire.TrayPlan {
	if len(plans) == 0 {
		return nil
	}
	out := make(map[string]assistantwire.TrayPlan, len(plans))
	for id, p := range plans {
		if tp, ok := project(p); ok {
			out[id] = tp
		}
	}
	return out
}

// BuildPlan builds one typed TrayPlan from scalar fields and an indexed task callback.
func BuildPlan(id, conversation, state, space string, createdAt time.Time, hasTasks bool, taskCount int, taskAt func(int) (todoID, startErr string)) assistantwire.TrayPlan {
	var tasks []assistantwire.TrayPlanTask
	if hasTasks {
		tasks = make([]assistantwire.TrayPlanTask, taskCount)
		for i := range taskCount {
			todoID, startErr := taskAt(i)
			tasks[i] = assistantwire.TrayPlanTask{TodoID: wireids.TodoID(todoID), Error: assistantwire.TrayStartError(startErr)}
		}
	}
	return assistantwire.TrayPlan{
		ID:           assistantwire.TrayPlanID(id),
		Conversation: conversation,
		State:        assistantwire.TrayPlanState(state),
		Space:        space,
		CreatedAt:    createdAt.Round(0),
		Tasks:        tasks,
	}
}

// PlanJSON is what a JSON plans loader answers from a store: the plans ids name, read by load, as one JSON object by
// id, null for an id the store lacks: the bytes json.Marshal of the plans decode makes, by id, writes ("null" when
// load fails). A row exactly as t's last read had it answers its last encoding, so decode runs only for a plan
// written since (#34657). t keeps the plans of its last read only, by id: a teller is one manager's.
func PlanJSON[P any](ctx context.Context, t *Teller, ids []string, load func(context.Context, []string) ([]db.TaskPlanRow, error), decode func(db.TaskPlanRow) P) []byte {
	rows, err := load(ctx, ids)
	t.planMu.Lock()
	defer t.planMu.Unlock()
	if err != nil {
		return []byte("null") // the plans unread: none, as before
	}
	kept := make(map[string]planKept, len(rows))
	for _, row := range rows {
		if k, ok := t.planRows[row.ID]; ok && k.raw != nil && k.same(row) {
			kept[row.ID] = k
			continue
		}
		raw, err := json.Marshal(decode(row))
		if err != nil {
			t.planRows = nil
			return nil // as the whole map's encoding failed before: no plans
		}
		kept[row.ID] = planKept{conversation: row.Conversation, state: row.State, createdAt: row.CreatedAt,
			updatedAt: row.UpdatedAt, tasks: sha256.Sum256(row.Tasks), raw: raw}
	}
	t.planRows = kept
	var b bytes.Buffer
	b.WriteByte('{')
	names := slices.Clone(ids)
	slices.Sort(names)
	for i, id := range slices.Compact(names) {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(id)
		b.Write(key)
		b.WriteByte(':')
		if k, ok := kept[id]; ok {
			b.Write(k.raw)
		} else {
			b.WriteString("null")
		}
	}
	b.WriteByte('}')
	return b.Bytes()
}

// Sessions are the round's agents' sessions, each list's in order: the sessions Round reads.
func Sessions(lists ...[]fleetlive.Input) []*proto.Session {
	var out []*proto.Session
	for _, list := range lists {
		for _, a := range list {
			out = append(out, a.Session)
		}
	}
	return out
}
