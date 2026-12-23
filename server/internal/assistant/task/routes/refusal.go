package routes

import (
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// untoldRetrySeconds is the Retry-After of an extension's route of a to-do it cannot be told about yet: what waits
// for its verdict is judged again after 30 seconds (the manager's todoChangedFlush).
const untoldRetrySeconds = 30

// Refusal is why an extension's request about a to-do is not answered: the to-do is not there for it (missingCode, missing), the
// store cannot tell (unavailable), or its verdict cannot be told yet.
type Refusal struct {
	missingCode          string
	missing, unavailable error
}

// NewRefusal is the Refusal that says missingCode and missing of a to-do that is not there, and unavailable when the store
// cannot tell.
func NewRefusal(missingCode string, missing, unavailable error) Refusal {
	return Refusal{missingCode: missingCode, missing: missing, unavailable: unavailable}
}

// Refuse writes the refusal and reports whether it did: of a to-do that is missing for the reader, or else one that is untold,
// storeErr being the store's error when that is why.
func (f Refusal) Refuse(w http.ResponseWriter, missing, untold bool, storeErr error) bool {
	switch {
	case missing:
		apierr.WriteCode(w, http.StatusNotFound, f.missingCode, f.missing)
	case !untold:
		return false
	case storeErr != nil:
		apierr.Write(w, http.StatusServiceUnavailable, f.unavailable)
	default:
		writeUntold(w)
	}
	return true
}

func writeUntold(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(untoldRetrySeconds))
	apierr.WriteCode(w, http.StatusServiceUnavailable, "todo_not_told_yet", i18n.Err("assistant-todos.not_told_yet"))
}
