// Package sessionspatch prepares fleet.sessions snapshots and patches for the manager's hub connection.
//
//persona:layer library
package sessionspatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// History keeps each machine's last list as seen by the hub, with one encoding buffer shared by all machines.
// Its zero value is ready to use. The caller serializes access through delivery.
type History struct {
	sent     map[string]sentList
	archived map[string]archivedSent
	sources  map[string]source
	enc      bytes.Buffer
}

// Reset forgets all the lists on a new connection and retains the encoding buffer.
func (h *History) Reset() {
	h.sent, h.sources, h.archived = nil, nil, nil
}

// Forget drops one machine's list so the next publication starts with a whole list.
func (h *History) Forget(machine string) { delete(h.sent, machine) }

// Prepare records the next list to send and returns its event and payload. An empty event means there is nothing to
// send. On a failed write to a patch-capable hub, the caller must forget the machine's list. What extensions may be told of
// (TodosTold) counts apart from the list, as it also goes by itself (Retell); a hub that takes no patches does not read it.
func (h *History) Prepare(msg assistantwire.FleetSessions, patches bool) (string, rpc.Marshaled) {
	// Compare json.Marshal's bytes by length and SHA-256 so unchanged lists need neither a send nor a retained copy
	// (#3197: 3.6 MB at 20 computers of 200 sessions, when each computer's last bytes were kept).
	h.enc.Reset()
	named := msg.TodosTold
	if msg.TodosTold = nil; !patches {
		named = nil
	}
	var b []byte // nil when the list does not encode, as json.Marshal gives
	var told sentList
	machine := string(msg.MachineID)
	last := h.sent[machine]
	if jsonv2.MarshalWrite(&h.enc, msg, json.DefaultOptionsV1()) == nil {
		told.listDigest, told.named = digestList(h.enc.Bytes()), digestNamed(named)
		if told.listDigest == last.listDigest && told.named == last.named {
			return "", nil
		}
		if msg.TodosTold = named; len(named) > 0 {
			ids, _ := json.Marshal(named)
			h.enc.Truncate(h.enc.Len() - 1) // its last field, where the encoder would write it
			h.enc.WriteString(`,"todos_told":` + string(ids) + `}`)
		}
		b = h.enc.Bytes()
	} else if last.n == 0 {
		return "", nil
	}
	event := assistantwire.EventFleetSessions
	if patches && b != nil {
		var patch []byte
		told.patch, patch = patchFleetSessions(msg, b, last.patch, told.named != last.named)
		if patch != nil {
			event, b = assistantwire.EventFleetSessionsPatch, patch
		}
	}
	if event == assistantwire.EventFleetSessions {
		b = bytes.Clone(b) // enc is the next list's: what is told is never written again
	}
	if h.sent == nil {
		h.sent = map[string]sentList{}
	}
	h.sent[machine] = told
	// As json.Marshal wrote them (rpc.Marshaled): the bus puts them into its line as they are. As json.RawMessage its
	// encoder checked and copied the whole list twice more to write the same line. A nil payload is told as null.
	return event, rpc.Marshaled(b)
}

// Retell is the patch that tells the hub which to-dos of machine's list extensions may be told of by name, and nothing else
// of the list: for a change that brings no list with it, and before one can be read again. An empty event means there is
// nothing to send: the hub was told these, or, when whole, it holds no list a patch can follow and is to be told the list. On a
// failed write the caller must forget the machine's list.
func (h *History) Retell(machine string, named []wireids.TodoID) (event string, patch rpc.Marshaled, whole bool) {
	last, listed := h.sent[machine]
	if listed && last.named == digestNamed(named) {
		return "", nil, false
	}
	if last.patch == nil {
		return "", nil, true
	}
	p := assistantwire.FleetSessionsPatch{MachineID: wireids.MachineID(machine), Base: &last.patch.patches,
		Rows: map[wireids.SessionID]assistantwire.FleetSessionRow{}, TodosTold: &named}
	if named == nil {
		named = []wireids.TodoID{}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", nil, true
	}
	next := *last.patch
	next.patches++
	last.named, last.patch = digestNamed(named), &next
	h.sent[machine] = last
	return assistantwire.EventFleetSessionsPatch, rpc.Marshaled(b), false
}

// TellAgain tells the hub, by tell, which to-dos of machine's list may be named (Retell), and reports whether it is to be told
// the whole list for it. An older hub, which does not take them (assistantwire.Hello TodosTold), is told of none.
func (h *History) TellAgain(machine string, named []wireids.TodoID, takes bool, tell func(event string, params any) error) (whole bool) {
	if !takes {
		return false
	}
	event, patch, whole := h.Retell(machine, named)
	if event != "" && tell(event, patch) != nil {
		h.Forget(machine)
		return true
	}
	return whole
}

type listDigest struct {
	n   int
	sum [sha256.Size]byte
}

func digestList(b []byte) listDigest { return listDigest{n: len(b), sum: sha256.Sum256(b)} }

func digestNamed(ids []wireids.TodoID) listDigest {
	if len(ids) == 0 {
		return listDigest{}
	}
	b, _ := json.Marshal(ids)
	return digestList(b)
}

// sentList is what the hub holds of one machine, as far as the manager can tell. A zero digest is no list or an
// encoding failure (told as null). An older hub needs only the whole list's digest. named is TodosTold's.
type sentList struct {
	listDigest
	named listDigest
	patch *sentListPatch
}

// sentListPatch keeps one digest per row, in addition to the ids in order and the two list fields' digests.
// None of it refers to the encoded list's bytes.
type sentListPatch struct {
	rows          map[wireids.SessionID]listDigest
	order         []wireids.SessionID
	muted, spaces listDigest
	patches       int
}

// patchFleetSessions indexes the rows exactly as they were encoded in full. If last is known, it also returns
// the patch that turns it into full. A list without a usable index is sent whole and leaves no patch base.
// renamed: which to-dos extensions may be told of changed.
func patchFleetSessions(msg assistantwire.FleetSessions, full []byte, last *sentListPatch, renamed bool) (*sentListPatch, []byte) {
	if len(full) > bus.MaxMessage-assistantwire.FleetSessionsEnvelopeBytes {
		return nil, nil // a patch must not bypass the whole list's bus limit
	}
	rest, rows, ok := proto.ScanSessionList(full)
	if !ok || len(rows) != len(msg.Sessions) {
		return nil, nil // includes sessions:null, which is distinct from sessions:[]
	}
	var fields struct {
		Muted  json.RawMessage `json:"muted"`
		Spaces json.RawMessage `json:"spaces"`
	}
	if json.Unmarshal(rest, &fields) != nil {
		return nil, nil
	}
	next := &sentListPatch{
		rows:   make(map[wireids.SessionID]listDigest, len(rows)),
		order:  make([]wireids.SessionID, len(rows)),
		muted:  digestList(fields.Muted),
		spaces: digestList(fields.Spaces),
	}
	p := assistantwire.FleetSessionsPatch{MachineID: msg.MachineID, Rows: make(map[wireids.SessionID]assistantwire.FleetSessionRow)}
	for i, row := range rows {
		id := wireids.SessionID(msg.Sessions[i].SessionID)
		if _, twice := next.rows[id]; twice || id == "" || !utf8.ValidString(string(id)) {
			return nil, nil
		}
		digest := digestList(row)
		next.rows[id], next.order[i] = digest, id
		if last != nil && last.rows[id] != digest {
			p.Rows[id] = assistantwire.FleetSessionRow(row)
		}
	}
	if last == nil {
		return next, nil
	}
	p.Base = &last.patches
	if !slices.Equal(next.order, last.order) {
		p.Order = &next.order
	}
	if next.muted != last.muted {
		if msg.Muted == nil {
			msg.Muted = []string{}
		}
		p.Muted = &msg.Muted
	}
	if next.spaces != last.spaces {
		if msg.Spaces == nil {
			msg.Spaces = []assistantwire.FleetSpace{}
		}
		p.Spaces = &msg.Spaces
	}
	if renamed {
		if msg.TodosTold == nil {
			msg.TodosTold = []wireids.TodoID{}
		}
		p.TodosTold = &msg.TodosTold
	}
	b, err := json.Marshal(p)
	const patchEnvelopeBytes = assistantwire.FleetSessionsEnvelopeBytes +
		len(assistantwire.EventFleetSessionsPatch) - len(assistantwire.EventFleetSessions)
	if err != nil || len(b) > bus.MaxMessage-patchEnvelopeBytes {
		return next, nil
	}
	next.patches = last.patches + 1
	return next, b
}
