package devicewire

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// BusMethod chooses the manager bus method for a node call: retirement cancellation and file copy/zip have dedicated
// lanes, read calls use the streaming read lane, and everything else is an ordinary node call.
func BusMethod(method string) buswire.Method[NodeCall, json.RawMessage] {
	switch {
	case nodeproto.SupportsRetireCancel(method):
		return RetireCallMethod
	case method == "file.copy" || method == "file.zip":
		return FileCallMethod
	case IsReadCallMethod(method):
		return ReadCallMethod
	default:
		return CallMethod
	}
}
