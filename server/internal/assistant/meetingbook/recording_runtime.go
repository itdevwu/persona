package meetingbook

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type WriterMode = extwire.RecordingWriterMode
type WriterSetting = extwire.RecordingWriterSetting
type DrainReceipt = extwire.RecordingDrainReceipt

const (
	WriterLegacy    = extwire.RecordingWriterLegacy
	WriterCandidate = extwire.RecordingWriterCandidate

	// WriterSettingKey is the Manager-scoped Postgres setting. Its JSON value is WriterSetting.
	WriterSettingKey = "assistant.recording_writer"
)

var (
	ErrRecordingWriterUnavailable = errors.New("the selected recording writer is unavailable")
	ErrRecordingWriterFrozen      = errors.New("recording writes are frozen for an explicit writer trial")
	ErrRecordingSelectionInvalid  = errors.New("recording writer selection is invalid")
)

// WriterControl supplies process-specific health and drain facts. extmgr owns the candidate process; the Assistant
// supplies the legacy layer adapter. Neither state machine is duplicated here.
type WriterControl interface {
	DrainWriter(context.Context) (DrainReceipt, error)
	StopWriter(context.Context, DrainReceipt) error
	RevokeWriter(context.Context) error
	ActiveCount(context.Context) (int, error)
}

type WriterSettingReader interface {
	Setting(context.Context, string, any) (bool, error)
}

// LoadWriterMode defaults an absent setting to legacy. Corrupt values and database errors fail closed with an error;
// the caller must not construct a legacy writer after either.
func LoadWriterMode(ctx context.Context, store WriterSettingReader) (WriterMode, error) {
	setting, err := LoadWriterSetting(ctx, store)
	if err != nil {
		return "", err
	}
	return setting.Mode, nil
}

// LoadWriterSetting reads and validates the complete durable selection, including its directory identity.
func LoadWriterSetting(ctx context.Context, store WriterSettingReader) (WriterSetting, error) {
	setting := WriterSetting{Mode: WriterLegacy}
	if store == nil {
		return setting, nil
	}
	found, err := store.Setting(ctx, WriterSettingKey, &setting)
	if err != nil {
		return WriterSetting{}, fmt.Errorf("%w: read: %v", ErrRecordingSelectionInvalid, err)
	}
	if !found {
		return WriterSetting{Mode: WriterLegacy}, nil
	}
	switch setting.Mode {
	case WriterLegacy, WriterCandidate:
		return setting, nil
	case "":
		return WriterSetting{}, fmt.Errorf("%w: empty mode", ErrRecordingSelectionInvalid)
	default:
		return WriterSetting{}, fmt.Errorf("%w: %q", ErrRecordingSelectionInvalid, setting.Mode)
	}
}

// NewConfiguredRecordingRuntime reads the Manager selection and verifies any persisted directory identity before the
// caller constructs a legacy Layer or starts a candidate. A disabled build never reads the selection.
func NewConfiguredRecordingRuntime(ctx context.Context, enabled bool, store WriterSettingReader, ports *Ports) (*RecordingRuntime, error) {
	if !enabled {
		return NewRecordingRuntime(false, WriterLegacy, ports), nil
	}
	setting, err := LoadWriterSetting(ctx, store)
	runtime := NewRecordingRuntime(true, setting.Mode, ports)
	if err != nil {
		runtime.FailSelection(err)
		return runtime, err
	}
	if setting.DirectoryID != "" {
		if err := runtime.VerifyExpectedDirectory(ctx, string(setting.DirectoryID)); err != nil {
			return runtime, err
		}
	}
	return runtime, nil
}

// RecordingRuntime is the only process-wide answer to "is recording present, which writer may run, and is it ready".
// Enter atomically checks readiness/freeze and registers work before any side effect.
type RecordingRuntime struct {
	mu      sync.Mutex
	trialMu sync.Mutex

	enabled           bool
	selected          WriterMode
	selectErr         error
	ports             *Ports
	expectedDirectory string
	directoryID       string
	legacy            recordinghost.Layer
	capture           recordingwire.Capture
	captureFacade     *candidateCaptureFacade
	control           WriterControl
	enhancement       CandidateEnhancementTransport
	roomTools         CandidateRoomToolTransport
	runID             string
	generation        uint64
	ready             bool
	verified          bool
	frozen            bool
	inFlight          int
	idle              chan struct{}
}

func NewRecordingRuntime(enabled bool, selected WriterMode, ports *Ports) *RecordingRuntime {
	r := &RecordingRuntime{enabled: enabled, selected: selected, ports: ports}
	if !enabled {
		r.selected = WriterLegacy
		return r
	}
	if selected != WriterLegacy && selected != WriterCandidate {
		r.selectErr = fmt.Errorf("%w: %q", ErrRecordingSelectionInvalid, selected)
	}
	if selected == WriterCandidate {
		r.captureFacade = newCandidateCaptureFacade(r)
		r.capture = r.captureFacade
	}
	return r
}

func (r *RecordingRuntime) Enabled() bool { return r != nil && r.enabled }

func (r *RecordingRuntime) Selected() WriterMode {
	if r == nil {
		return ""
	}
	return r.selected
}

func (r *RecordingRuntime) SelectionError() error {
	if r == nil {
		return ErrRecordingWriterUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectErr
}

// RoutesControlled reports that native legacy handlers must not serve recording business routes: either the
// candidate owns them, or startup selection/directory verification failed and every writer stays closed.
func (r *RecordingRuntime) RoutesControlled() bool {
	if r == nil || !r.enabled {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selected == WriterCandidate || r.selectErr != nil
}

// FailSelection closes all writer admission after a startup identity or configuration verification failure.
func (r *RecordingRuntime) FailSelection(err error) {
	if r == nil || err == nil {
		return
	}
	r.mu.Lock()
	r.selectErr = err
	r.ready = false
	r.mu.Unlock()
}

func (r *RecordingRuntime) Ports() *Ports {
	if r == nil {
		return nil
	}
	return r.ports
}

func (r *RecordingRuntime) SetControl(control WriterControl) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.control = control
	r.mu.Unlock()
}

func (r *RecordingRuntime) BindLegacy(layer recordinghost.Layer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.selectErr != nil || r.selected != WriterLegacy {
		return
	}
	r.legacy = layer
	r.control = &legacyWriterControl{layer: layer}
	r.capture = recordinghost.CaptureOf(layer)
	r.verified = layer != nil
	r.ready = layer != nil && !r.frozen
}

// SetCandidateReady is called only by the generation-bound Manager coordinator after verification. Changing run id
// always revokes readiness first; a stale callback cannot mark the replacement ready.
func (r *RecordingRuntime) SetCandidateReady(runID string, generation uint64, ready bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected != WriterCandidate || r.selectErr != nil {
		return
	}
	if runID != r.runID || generation != r.generation || runID == "" {
		// A stale callback cannot rebind the runtime to its own identity. The coordinator installs a new identity
		// separately through BindCandidateRun after observing the new process generation.
		return
	}
	if ready {
		r.verified = true
	}
	r.ready = ready && r.verified && !r.frozen
}

// BindCandidateRun installs the current verified run identity without opening admission.
func (r *RecordingRuntime) BindCandidateRun(runID string, generation uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.runID, r.generation = runID, generation
	r.ready, r.verified = false, false
	r.mu.Unlock()
}

func (r *RecordingRuntime) RunIdentity() (runID string, generation uint64) {
	if r == nil {
		return "", 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runID, r.generation
}

// BindCandidateCapture attaches the bridge built for exactly the current run. A stale bridge is closed and rejected.
func (r *RecordingRuntime) BindCandidateCapture(runID string, generation uint64, bridge CaptureBridgePort) error {
	if r == nil || bridge == nil {
		return errors.New("candidate capture bridge is unavailable")
	}
	r.mu.Lock()
	match := r.selected == WriterCandidate && r.selectErr == nil && r.runID == runID && runID != "" && r.generation == generation
	facade := r.captureFacade
	r.mu.Unlock()
	if !match || facade == nil {
		closeCaptureBridge(bridge)
		return errors.New("candidate capture run identity does not match the current generation")
	}
	facade.swap(bridge)
	return nil
}

// ClearCandidateCapture detaches a matching exited run. A late old exit cannot clear the replacement's bridge.
func (r *RecordingRuntime) ClearCandidateCapture(runID string, generation uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	match := r.runID == runID && r.generation == generation
	facade := r.captureFacade
	r.mu.Unlock()
	if match && facade != nil {
		facade.clear()
	}
}

// CloseCandidateCapture closes current and retired bridges at Manager shutdown, including residual feeds.
func (r *RecordingRuntime) CloseCandidateCapture() {
	if r == nil {
		return
	}
	r.mu.Lock()
	facade := r.captureFacade
	r.mu.Unlock()
	if facade != nil {
		facade.closeAll()
	}
}

// RecordingConnectionIDs returns the selected writer's real open phone/Capture connection ids.
func (r *RecordingRuntime) RecordingConnectionIDs(ctx context.Context) (map[string]bool, error) {
	if r == nil {
		return nil, errors.New("recording runtime is unavailable")
	}
	r.mu.Lock()
	control := r.control
	r.mu.Unlock()
	connections, ok := control.(interface {
		ConnectionIDs(context.Context) (map[string]bool, error)
	})
	if !ok {
		return nil, errors.New("active recording connection state is unavailable")
	}
	return connections.ConnectionIDs(ctx)
}

func (r *RecordingRuntime) Ready() bool {
	if r == nil || !r.enabled {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectErr == nil && !r.frozen && r.ready
}

// Enter admits one production write/stream. The returned release is idempotent. Freeze and the admission increment
// are serialized by r.mu, closing the check-then-freeze race.
func (r *RecordingRuntime) Enter(ctx context.Context) (func(), error) {
	if r == nil || !r.enabled || r.selectErr != nil {
		return nil, ErrRecordingWriterUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.frozen {
		r.mu.Unlock()
		return nil, ErrRecordingWriterFrozen
	}
	if !r.ready {
		r.mu.Unlock()
		return nil, ErrRecordingWriterUnavailable
	}
	r.inFlight++
	if r.inFlight == 1 {
		r.idle = make(chan struct{})
	}
	idle := r.idle
	r.mu.Unlock()
	_ = idle
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.inFlight--
			if r.inFlight == 0 && r.idle != nil {
				close(r.idle)
				r.idle = nil
			}
			r.mu.Unlock()
		})
	}, nil
}

func (r *RecordingRuntime) Freeze(ctx context.Context) error {
	if r == nil || !r.enabled {
		return ErrRecordingWriterUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.frozen, r.ready = true, false
	r.mu.Unlock()
	return nil
}

// Resume reopens the same verified writer after a canceled drain. It never constructs a replacement writer.
func (r *RecordingRuntime) Resume() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.frozen = false
	r.ready = r.verified && (r.selected == WriterLegacy || r.selected == WriterCandidate && r.runID != "")
	r.mu.Unlock()
}

func (r *RecordingRuntime) waitHost(ctx context.Context) error {
	r.mu.Lock()
	if r.inFlight == 0 {
		r.mu.Unlock()
		return nil
	}
	idle := r.idle
	r.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Drain waits for request-scoped host work and asks the selected writer for its authoritative process/task receipt.
func (r *RecordingRuntime) Drain(ctx context.Context) (DrainReceipt, error) {
	if r == nil {
		return DrainReceipt{}, ErrRecordingWriterUnavailable
	}
	r.mu.Lock()
	control, mode, runID, generation, directory := r.control, r.selected, r.runID, r.generation, ""
	r.mu.Unlock()
	if err := r.waitHost(ctx); err != nil {
		return DrainReceipt{}, err
	}
	if control == nil {
		return DrainReceipt{}, fmt.Errorf("%w: no drain control", ErrRecordingWriterUnavailable)
	}
	receipt, err := control.DrainWriter(ctx)
	if err != nil {
		return receipt, err
	}
	if receipt.Mode == "" {
		receipt.Mode = mode
	}
	if receipt.RunID == "" {
		receipt.RunID = extwire.RecordingRunID(runID)
	}
	if receipt.Generation == 0 {
		receipt.Generation = generation
	}
	if receipt.DirectoryID == "" {
		receipt.DirectoryID = extwire.RecordingDirectoryID(directory)
	}
	r.mu.Lock()
	receipt.InFlight = r.inFlight
	r.mu.Unlock()
	receipt.DrainedAt = time.Now().UTC()
	return receipt, nil
}

func (r *RecordingRuntime) Stop(ctx context.Context, receipt DrainReceipt) error {
	r.mu.Lock()
	control := r.control
	r.mu.Unlock()
	if control == nil {
		return fmt.Errorf("%w: no stop control", ErrRecordingWriterUnavailable)
	}
	return control.StopWriter(ctx, receipt)
}

func (r *RecordingRuntime) Revoke(ctx context.Context) error {
	r.mu.Lock()
	control := r.control
	r.mu.Unlock()
	if control == nil {
		return nil
	}
	return control.RevokeWriter(ctx)
}

func (r *RecordingRuntime) Capture() recordingwire.Capture {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capture
}

func (r *RecordingRuntime) SetCapture(capture recordingwire.Capture) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.capture = capture
	r.mu.Unlock()
}

func (r *RecordingRuntime) LegacyLayer() recordinghost.Layer {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.legacy
}
