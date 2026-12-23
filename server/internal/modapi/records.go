package modapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Structured record storage for built-in modules. The request and result types are the manager-side record
// contract used by installed extensions (internal/proto): exact logical collections and keys, bounded reads,
// sort-key or commit-sequence scans, and atomic batches with expected revisions and collection high-water guards.
// A module sees only the collections its manifest declares; the host supplies the isolated storage scope.

type (
	RecordCollection   = proto.RecordCollection
	RecordLogicalKey   = proto.RecordLogicalKey
	RecordRequestID    = proto.RecordRequestID
	RecordRevision     = proto.RecordRevision
	RecordSequence     = proto.RecordSequence
	RecordOpKind       = proto.RecordOpKind
	RecordScanOrder    = proto.RecordScanOrder
	RecordOperation    = proto.RecordOperation
	RecordGuard        = proto.RecordGuard
	StorageRecord      = proto.StorageRecord
	RecordLookup       = proto.RecordLookup
	RecordGetQuery     = proto.RecordGetQuery
	RecordGetResult    = proto.RecordGetResult
	RecordScanQuery    = proto.RecordScanQuery
	RecordScanResult   = proto.RecordScanResult
	RecordCommitHead   = proto.RecordCommitHead
	RecordCommitResult = proto.RecordCommitResult
)

const (
	RecordOpCheck  = proto.RecordOpCheck
	RecordOpPut    = proto.RecordOpPut
	RecordOpRemove = proto.RecordOpRemove

	RecordScanSortAsc  = proto.RecordScanSortAsc
	RecordScanSortDesc = proto.RecordScanSortDesc
	RecordScanSeqAsc   = proto.RecordScanSeqAsc

	RecordCommitStaging   = proto.RecordCommitStaging
	RecordCommitCommitted = proto.RecordCommitCommitted

	RecordCollectionBytes = proto.RecordCollectionBytes
	RecordKeyBytes        = proto.RecordKeyBytes
	RecordSortKeyBytes    = proto.RecordSortKeyBytes
	RecordValueBytes      = proto.RecordValueBytes
	RecordGetKeys         = proto.RecordGetKeys
	RecordScanLimit       = proto.RecordScanLimit
	RecordCollections     = proto.RecordCollections
)

var (
	// ErrRecordInvalid is a malformed query, operation, guard or batch.
	ErrRecordInvalid = proto.ErrRecordInvalid
	// ErrRecordConflict is a failed expected revision, high-water guard or idempotent replay. Nothing commits.
	ErrRecordConflict = proto.ErrRecordConflict
	// ErrRecordCursor is a scan cursor that no longer matches its query or snapshot.
	ErrRecordCursor = proto.ErrRecordCursor
	// ErrRecordExpired is a staged batch or request receipt past its five-minute window.
	ErrRecordExpired = proto.ErrRecordExpired
	// ErrRecordQuota is a value, collection, space or manager storage limit.
	ErrRecordQuota = proto.ErrQuota

	// ErrRecordCollectionDenied means the collection is not in this module's record_collections manifest slot.
	ErrRecordCollectionDenied = errors.New("record collection is not declared by this module")
	// ErrRecordUnavailable means no record store is installed or the module's storage scope is not usable.
	ErrRecordUnavailable = errors.New("module record storage is unavailable")
	// ErrRecordBusy means the module has too many queued reads or writes.
	ErrRecordBusy = errors.New("module record storage is busy")
	// ErrRecordUnknown means a commit may have taken effect but its outcome was lost. Retry the same RequestID;
	// never substitute a new one.
	ErrRecordUnknown = errors.New("module record commit outcome is unknown")
)

// NewRecordRequestID returns a fresh idempotency identity for RecordCommitRequest. A module keeps the id when it
// retries a commit whose outcome is unknown; the host rejects an id older than the five-minute receipt window.
func NewRecordRequestID() RecordRequestID {
	return RecordRequestID(fmt.Sprintf("%d:%s", time.Now().UnixMilli(), rand.Text()))
}

// RecordCommitRequest is one atomic batch. Guards check collection high-water sequences; each operation's
// Expected revision checks one record (zero requires absence). Operations in one request either all commit or
// none do. RequestID is optional: leave it empty for one attempt, or use NewRecordRequestID and keep it for retries.
type RecordCommitRequest struct {
	RequestID RecordRequestID
	Guards    []RecordGuard
	Ops       []RecordOperation
}

// RecordsPort is the per-module structured store. Get keeps the requested key order and reports missing keys
// explicitly; Scan returns one bounded page and an opaque continuation; Commit publishes one atomic batch.
// Every collection named by a query, guard or operation must be declared in the module's manifest.
type RecordsPort interface {
	Get(ctx context.Context, query RecordGetQuery) (RecordGetResult, error)
	Scan(ctx context.Context, query RecordScanQuery) (RecordScanResult, error)
	Commit(ctx context.Context, batch RecordCommitRequest) (RecordCommitResult, error)
}

// RecordSpace is a module identity and its declared collections for the host-side backend. The kernel creates
// one per loaded module; a module cannot choose another id or widen the collection list.
type RecordSpace struct {
	ModuleID    ModuleID
	Collections []string
}

// RecordBackend is the manager-scoped storage engine behind RecordsPort. It is wired once through modapi.Ports;
// ModuleID and Collections identify the caller. Implementations must keep different managers and modules apart.
type RecordBackend interface {
	GetRecords(ctx context.Context, space RecordSpace, query RecordGetQuery) (RecordGetResult, error)
	ScanRecords(ctx context.Context, space RecordSpace, query RecordScanQuery) (RecordScanResult, error)
	CommitRecords(ctx context.Context, space RecordSpace, batch RecordCommitRequest) (RecordCommitResult, error)
}
