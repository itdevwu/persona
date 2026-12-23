package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// A switch of a long conversation goes on before its summary is written. Its handoff then keeps what the summary is
// written from under owedSummaryKey, so a restart can write it again, and the summary goes with one message only:
//
//   - The first message takes the handoff. When the summary came in time it is part of it.
//   - Otherwise the message's acceptance leaves a handoff of the owed part alone, marked lateSummaryKey. It is nothing
//     to carry yet (ConversationPendingHandoff skips it).
//   - SettleOwedSummary puts the summary in, and the next message takes it like any handoff an idle acceptance kept.
//
// A rejected switch, and a later one that is accepted, drop it with the rest of the handoff.
const (
	owedSummaryKey = "summary_due"
	lateSummaryKey = "late"
)

var owedSummaryMark = []byte(`"` + owedSummaryKey + `"`) // a quote inside text is escaped, so only the field matches

// owedHandoff is what an accepted input leaves of the handoff it carried: nil, or the part its summary still needs.
func owedHandoff(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if !bytes.Contains(raw, owedSummaryMark) || json.Unmarshal(raw, &fields) != nil || len(fields[owedSummaryKey]) == 0 {
		return nil
	}
	kept := map[string]json.RawMessage{lateSummaryKey: json.RawMessage("true")}
	for _, key := range []string{owedSummaryKey, "from_engine", "native_session_id", "transcript_path"} { // where to look a detail up
		if raw, ok := fields[key]; ok {
			kept[key] = raw
		}
	}
	left, err := json.Marshal(kept)
	if err != nil {
		return nil
	}
	return left
}

// onlyOwed reports whether a handoff is only what a summary is still to be written from.
func onlyOwed(raw []byte) bool {
	var fields map[string]json.RawMessage
	return bytes.Contains(raw, owedSummaryMark) && json.Unmarshal(raw, &fields) == nil &&
		len(fields[owedSummaryKey]) > 0 && len(fields[lateSummaryKey]) > 0
}

// spendHandoffTx takes from the accepted switch to segment the handoff an accepted input carried, except for what its
// summary still needs. epoch is the one the switch began at, or below 0 for any.
func spendHandoffTx(ctx context.Context, tx pgx.Tx, machine, session, segment string, epoch int64) error {
	rows, err := tx.Query(ctx, `SELECT operation_id,handoff FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND phase='accepted' AND handoff IS NOT NULL
	 AND target_segment=$3 AND ($4::bigint<0 OR expected_epoch=$4) FOR UPDATE`, machine, session, segment, epoch)
	if err != nil {
		return err
	}
	type spent struct {
		operation string
		handoff   []byte
	}
	carried, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (s spent, err error) {
		return s, row.Scan(&s.operation, &s.handoff)
	})
	if err != nil {
		return err
	}
	for _, s := range carried {
		if _, err := tx.Exec(ctx, `UPDATE conversation_switches SET handoff=$4 WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, s.operation, owedHandoff(s.handoff)); err != nil {
			return err
		}
	}
	return nil
}

// OwedSummary is a switch whose summary is still to be written.
type OwedSummary struct {
	MachineID, SessionID, OperationID string
	CreatedAt                         time.Time
	Handoff                           json.RawMessage
}

// OwedSummaries is every switch whose summary is still to be written, for a manager that has just started.
func (d *DB) OwedSummaries(ctx context.Context) ([]OwedSummary, error) {
	if d.sets&ManagerSet == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT w.logical_machine,w.logical_session,w.operation_id,w.created_at,w.handoff FROM conversation_switches w
	 JOIN logical_conversations c ON c.machine_id=w.logical_machine AND c.session_id=w.logical_session AND c.deleted_at IS NULL
	 WHERE w.handoff IS NOT NULL AND position($1::bytea IN w.handoff)>0 ORDER BY w.created_at DESC`, owedSummaryMark)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (o OwedSummary, err error) {
		return o, row.Scan(&o.MachineID, &o.SessionID, &o.OperationID, &o.CreatedAt, (*[]byte)(&o.Handoff))
	})
}

// SummaryOwed reports whether a switch's summary is still to be written.
func (d *DB) SummaryOwed(ctx context.Context, machine, session, operation string) (owed bool, err error) {
	err = d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_switches w
	 JOIN logical_conversations c ON c.machine_id=w.logical_machine AND c.session_id=w.logical_session AND c.deleted_at IS NULL
	 WHERE w.logical_machine=$1 AND w.logical_session=$2 AND w.operation_id=$3 AND w.handoff IS NOT NULL AND position($4::bytea IN w.handoff)>0)`,
		machine, session, operation, owedSummaryMark).Scan(&owed)
	return owed, err
}

// SettleOwedSummary replaces the handoff of a switch that still owes its summary with edit's (nil: none is left). It
// is settled as well when nothing is owed any more: the switch was rejected, a later one took over, or the conversation
// is gone. It is not settled while an input is on its way: that input's acceptance would discard a summary it did not
// carry. The caller tries again.
func (d *DB) SettleOwedSummary(ctx context.Context, machine, session, operation string, edit func(json.RawMessage) (json.RawMessage, error)) (settled bool, err error) {
	err = conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockConversationRootForDelivery(ctx, tx, machine, session); err != nil {
			return err
		}
		var raw []byte
		var sending bool
		err := tx.QueryRow(ctx, `SELECT w.handoff,EXISTS(SELECT 1 FROM conversation_inputs i WHERE i.logical_machine=$1 AND i.logical_session=$2 AND i.state IN ('sending','in_doubt'))
		 FROM conversation_switches w JOIN logical_conversations c ON c.machine_id=w.logical_machine AND c.session_id=w.logical_session AND c.deleted_at IS NULL
		 WHERE w.logical_machine=$1 AND w.logical_session=$2 AND w.operation_id=$3 AND w.handoff IS NOT NULL FOR UPDATE OF w`, machine, session, operation).Scan(&raw, &sending)
		if errors.Is(err, pgx.ErrNoRows) {
			settled = true
			return nil
		}
		if err != nil {
			return err
		}
		if !bytes.Contains(raw, owedSummaryMark) {
			settled = true
			return nil
		}
		if sending {
			return nil
		}
		next, err := edit(raw)
		if err != nil {
			return err
		}
		settled = true
		_, err = tx.Exec(ctx, `UPDATE conversation_switches SET handoff=$4,updated_at=now() WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation, []byte(next))
		return err
	})
	return settled && err == nil, err
}
