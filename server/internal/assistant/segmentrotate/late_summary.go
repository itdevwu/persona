package segmentrotate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// FirstMessageWait is how long after a switch was asked for its first message may wait for the summary. Past it the
	// message goes with the recent turns, and the summary with the next one.
	FirstMessageWait = 8 * time.Second
	// lateSummaryCalls bounds the summaries written at once: many conversations can be switched together.
	lateSummaryCalls = 4
	// storedHandoffMaxBytes is the most a handoff takes of a switch's record, which holds 262144 bytes
	// (db.PutConversationHandoff). The rest is for the policy a lead's preparation adds (prepared_supervision).
	storedHandoffMaxBytes = 262144 - 48<<10
	// owedCheckEvery is how often it is looked up whether a summary being written is still owed.
	owedCheckEvery = 2 * time.Second
	// movedOn is a receipt's reason when a summary was given up because nothing owed it any more.
	movedOn = "the conversation moved on before the summary was written"
)

var errMovedOn = errors.New(movedOn)

// summaryRequest is a conversation as the model that summarizes it reads it.
type summaryRequest struct {
	History   []prompts.HandoffTurn `json:"history"`
	Execution map[string]string     `json:"previous_execution,omitempty"`
	Previous  string                `json:"previous_summary"`
}

// SummaryDue is what a new summary is written from. A switch that went on without it keeps this in its handoff, as
// "summary_due", until the summary is in or cannot be had (db.SettleOwedSummary).
type SummaryDue struct {
	id      string // the switch that began it; a handoff forwarded to a later one keeps it
	input   summaryRequest
	partial bool // whether some of the history is missing even from the summary
}

// newSummaryDue is what the turns' summary is written from. A stored handoff cannot hold a NUL.
func newSummaryDue(previous, launcher, model string, turns []prompts.HandoffTurn) *SummaryDue {
	in := summaryRequest{History: make([]prompts.HandoffTurn, 0, len(turns)), Previous: strings.ReplaceAll(previous, "\x00", "")}
	if launcher != "" || model != "" {
		in.Execution = map[string]string{"launcher": launcher, "model": model}
	}
	for _, t := range turns {
		in.History = append(in.History, prompts.HandoffTurn{Role: t.Role, Text: strings.ReplaceAll(t.Text, "\x00", "")})
	}
	return &SummaryDue{input: in}
}

// Without is what the handoff of switch id keeps while it is without the summary, and that some history is missing from
// it. partial is whether some is missing even with the summary.
func (d *SummaryDue) Without(id string, partial bool) (due *SummaryDue, missing bool) {
	return &SummaryDue{id: id, input: d.input, partial: partial}, true
}

// Write asks run for the summary and puts it into h. The earlier summary stays when run gives none.
func (d *SummaryDue) Write(ctx context.Context, h *prompts.SegmentHandoff, timeout time.Duration, run SummaryWriter) (proto.HandoffSummarySource, string, error) {
	input, err := json.Marshal(d.input)
	if err != nil {
		return proto.HandoffSummaryNone, "", err
	}
	h.Partial = h.Partial || d.partial
	return Summarize(ctx, h, timeout, d.input.Previous, func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return run(ctx, string(input))
	})
}

type summaryDueWire struct {
	ID      string         `json:"id,omitempty"`
	Input   summaryRequest `json:"input"`
	Partial bool           `json:"partial,omitempty"`
}

// MarshalJSON is d as a handoff keeps it.
func (d SummaryDue) MarshalJSON() ([]byte, error) {
	return json.Marshal(summaryDueWire{ID: d.id, Input: d.input, Partial: d.partial})
}

// UnmarshalJSON reads d back.
func (d *SummaryDue) UnmarshalJSON(raw []byte) error {
	var w summaryDueWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	d.id, d.input, d.partial = w.ID, w.Input, w.Partial
	return nil
}

// summaryOwed reads what handoff's summary is still to be written from; false when none is owed.
func summaryOwed(handoff json.RawMessage) (*SummaryDue, bool) {
	var owed struct {
		Due *SummaryDue `json:"summary_due"`
	}
	if !bytes.Contains(handoff, []byte(`"summary_due"`)) || json.Unmarshal(handoff, &owed) != nil || owed.Due == nil || len(owed.Due.input.History) == 0 {
		return nil, false
	}
	return owed.Due, true
}

// FitStored is handoff as a switch's record can hold it: of what its summary is still to be written from, the oldest
// turns are left out. When none fits, it goes without a new summary.
func FitStored(handoff json.RawMessage) (json.RawMessage, error) {
	over := len(handoff) - storedHandoffMaxBytes
	due, owed := summaryOwed(handoff)
	if !owed || over <= 0 {
		return handoff, nil
	}
	turns := due.input.History
	for over > 0 && len(turns) > 0 {
		raw, err := json.Marshal(turns[0])
		if err != nil {
			return nil, err
		}
		over -= len(raw) + 1
		turns = turns[1:]
	}
	if len(turns) == 0 {
		return settleHandoff(handoff, prompts.SegmentHandoff{}, proto.HandoffSummaryNone, "the conversation is too big to keep for a summary")
	}
	due.input.History, due.partial = turns, true
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(handoff, &fields); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(due)
	if err != nil {
		return nil, err
	}
	fields["summary_due"] = raw
	return json.Marshal(fields)
}

// settleHandoff is a handoff that owed a summary with the one written, or with why there is none. Of a handoff whose
// message has gone (it is marked late) nothing is left without a summary: the message had the rest.
func settleHandoff(handoff json.RawMessage, h prompts.SegmentHandoff, source proto.HandoffSummarySource, fallback string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(handoff, &fields); err != nil {
		return nil, err
	}
	delete(fields, "summary_due")
	set := map[string]any{"summary_source": source, "summary_fallback": fallback}
	switch {
	case source == proto.HandoffSummaryModel:
		set = map[string]any{"summary": h.Summary, "summary_source": source, "partial": h.Partial}
	case len(fields["late"]) > 0:
		return nil, nil
	case len(fields["summary"]) > 0:
		set["summary_source"] = proto.HandoffSummaryPrevious
	}
	for name, v := range set {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	return json.Marshal(fields)
}

// HoldsBack reports whether handoff is a late summary that text, a slash command, goes without: a context block in front
// would hide the command from the engine. The summary stays for the message after it.
func HoldsBack(handoff json.RawMessage, text string) bool {
	var h struct {
		Late bool `json:"late"`
	}
	return strings.HasPrefix(strings.TrimSpace(text), "/") && json.Unmarshal(handoff, &h) == nil && h.Late
}

// LateSummaries writes the summaries of switches that did not wait for them. The zero value is ready.
type LateSummaries struct {
	mu    sync.Mutex
	jobs  map[lateSummaryKey]*lateSummary
	slots chan struct{}
	// recovered: the summaries owed from before this start were taken up.
	recovered bool
}

type lateSummaryKey struct {
	conversation Ref
	operation    string
}

type lateSummary struct {
	due   string        // SummaryDue.id
	until time.Time     // the first message waits no longer than this
	done  chan struct{} // closed when the handoff has the summary, or will not get one
}

// LateSummaryStore holds the handoffs of switches that owe their summary (db.DB).
type LateSummaryStore interface {
	SettleOwedSummary(ctx context.Context, machine, session, operation string, edit func(json.RawMessage) (json.RawMessage, error)) (bool, error)
	OwedSummaries(ctx context.Context) ([]db.OwedSummary, error)
	SummaryOwed(ctx context.Context, machine, session, operation string) (bool, error)
}

// SummaryWriter asks the knowledge-processing model for a summary of input, a conversation as JSON.
type SummaryWriter func(ctx context.Context, input string) (assistantwire.ModelCompleteResult, error)

// SummarySettled is told how a switch's summary ended, for the log and the switch's receipt. summary is "" when none was
// written.
type SummarySettled func(ctx context.Context, s db.OwedSummary, summary string, source proto.HandoffSummarySource, fallback string)

// LateSummaryRun is what writing a late summary takes from the assistant.
type LateSummaryRun struct {
	store   LateSummaryStore
	timeout time.Duration
	write   SummaryWriter
	settled SummarySettled
	logf    func(string, ...any)
}

// NewLateSummaryRun keeps summaries in store, gives the model timeout for each and tells settled how it ended.
func NewLateSummaryRun(store LateSummaryStore, timeout time.Duration, write SummaryWriter, settled SummarySettled, logf func(string, ...any)) LateSummaryRun {
	return LateSummaryRun{store: store, timeout: timeout, write: write, settled: settled, logf: logf}
}

// Start writes the summary s owes, if any and if it is not being written yet, in the background. ctx is the service's:
// the summary outlives the pass that started it.
func (l *LateSummaries) Start(ctx context.Context, run LateSummaryRun, s db.OwedSummary) {
	due, ok := summaryOwed(s.Handoff)
	if !ok {
		return
	}
	key := lateSummaryKey{NewRef(s.MachineID, s.SessionID), s.OperationID}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.jobs[key] != nil {
		return
	}
	if l.jobs == nil {
		l.jobs, l.slots = map[lateSummaryKey]*lateSummary{}, make(chan struct{}, lateSummaryCalls)
	}
	ctx = db.Background(ctx)
	job := &lateSummary{due: due.id, until: s.CreatedAt.Add(FirstMessageWait), done: make(chan struct{})}
	l.jobs[key] = job
	go func() {
		source, summary, fallback, ended := l.write(ctx, run, s, due)
		l.mu.Lock()
		delete(l.jobs, key)
		l.mu.Unlock()
		close(job.done) // the message does not wait for the bookkeeping
		if ended {
			run.settled(ctx, s, summary, source, fallback)
		}
	}()
}

// write has the summary written and stored. ended is false when the service stops first: what is owed stays for the next
// start.
func (l *LateSummaries) write(ctx context.Context, run LateSummaryRun, s db.OwedSummary, due *SummaryDue) (source proto.HandoffSummarySource, summary, fallback string, ended bool) {
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return source, "", "", false
	}
	var draft prompts.SegmentHandoff
	watched, stop := whileOwed(ctx, run.store, s)
	source, fallback, err := due.Write(watched, &draft, run.timeout, run.write)
	<-l.slots
	stop() // what is stored next is owed no more
	if err != nil {
		return proto.HandoffSummaryNone, "", movedOn, errors.Is(context.Cause(watched), errMovedOn)
	}
	stored, ended := settleSummary(ctx, run, s, draft, source, fallback)
	if ended && !stored {
		return proto.HandoffSummaryNone, "", movedOn, true
	}
	if source == proto.HandoffSummaryModel {
		summary = draft.Summary
	}
	return source, summary, fallback, ended
}

// whileOwed is ctx until the summary of s is owed no more, with errMovedOn as its cause then: the switch was turned down
// or cancelled, a later one took over, the conversation is gone, or another pass's summary went in. That is looked up
// before it returns, and every owedCheckEvery after; a lookup that fails tells nothing.
func whileOwed(ctx context.Context, store LateSummaryStore, s db.OwedSummary) (context.Context, context.CancelFunc) {
	watched, cancel := context.WithCancelCause(ctx)
	check := func() bool {
		look, done := context.WithTimeout(ctx, owedCheckEvery) // not watched's: a lookup cut short costs its connection
		defer done()
		owed, err := store.SummaryOwed(look, s.MachineID, s.SessionID, s.OperationID)
		if err == nil && !owed {
			cancel(errMovedOn)
		}
		return err != nil || owed
	}
	if check() {
		go func() {
			tick := time.NewTicker(owedCheckEvery)
			defer tick.Stop()
			for {
				select {
				case <-watched.Done():
					return
				case <-tick.C:
				}
				if !check() {
					return
				}
			}
		}()
	}
	return watched, func() { cancel(nil) }
}

// settleSummary stores the summary, trying again while a message is on its way or the store is busy. stored is whether
// the handoff still owed it.
func settleSummary(ctx context.Context, run LateSummaryRun, s db.OwedSummary, draft prompts.SegmentHandoff, source proto.HandoffSummarySource, fallback string) (stored, ended bool) {
	failed := false
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		stored = false
		settled, err := run.store.SettleOwedSummary(ctx, s.MachineID, s.SessionID, s.OperationID, func(handoff json.RawMessage) (json.RawMessage, error) {
			stored = true
			return settleHandoff(handoff, draft, source, fallback)
		})
		if settled && err == nil {
			return stored, true
		}
		if err != nil && ctx.Err() == nil && !failed {
			failed = true
			run.logf("assistant: storing the summary of switch %s: %v; trying again", s.OperationID, err)
		}
		select {
		case <-ctx.Done():
			return false, false
		case <-time.After(wait):
		}
	}
}

// holding is the job a message to conversation may still wait for: of the summary due, or with "" of any. nil: none.
func (l *LateSummaries) holding(conversation Ref, due string) (latest *lateSummary) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, job := range l.jobs {
		if key.conversation == conversation && (due == "" || job.due == due) && time.Now().Before(job.until) && (latest == nil || job.until.After(latest.until)) {
			latest = job
		}
	}
	return latest
}

// Wait holds a switched conversation's next message back until the summary its handoff owes is in, but no longer than
// FirstMessageWait after the switch was asked for. It reports whether it waited. handoff reads what the message would
// carry; it is asked only when there may be something to wait for.
func (l *LateSummaries) Wait(ctx context.Context, conversation Ref, handoff func() (json.RawMessage, error)) (bool, error) {
	if l.holding(conversation, "") == nil {
		return false, nil
	}
	raw, err := handoff()
	if err != nil {
		return false, err
	}
	due, owed := summaryOwed(raw)
	if !owed {
		return false, nil
	}
	job := l.holding(conversation, due.id)
	if job == nil {
		return false, nil
	}
	wait, cancel := context.WithDeadline(ctx, job.until)
	defer cancel()
	select {
	case <-job.done:
	case <-wait.Done():
	}
	return true, ctx.Err()
}

// Recover takes up, once, the summaries that were still to be written when the service last stopped.
func (l *LateSummaries) Recover(ctx context.Context, run LateSummaryRun) error {
	l.mu.Lock()
	recovered := l.recovered
	l.recovered = true
	l.mu.Unlock()
	if recovered {
		return nil
	}
	owed, err := run.store.OwedSummaries(db.Background(ctx))
	if err != nil {
		l.mu.Lock()
		l.recovered = false
		l.mu.Unlock()
		return err
	}
	for _, s := range owed {
		l.Start(ctx, run, s)
	}
	return nil
}
