package history

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Source is one request's fixed view of Health history. The Manager opens it once per request or export and keeps one
// database snapshot for every page; Close ends that snapshot.
type Source = assistantwire.HealthHistorySource

// sourceOpener is implemented by the Manager database. Its result type lives in assistantwire so the history package
// stays independent of db and the Assistant root needs no adapter code.
type sourceOpener interface {
	OpenHealthRecordHistory(context.Context) (assistantwire.HealthHistorySource, error)
}
