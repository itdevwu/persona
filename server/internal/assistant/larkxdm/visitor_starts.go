package larkxdm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start a visitor's tree makes (a conversation, an Agent, a scheduled run, a child of any of them) runs under the
// session id the hub gives it, kept in a book of its own as that visitor's before its computer is asked, or under one its
// runtime picks; a start that cannot be kept so is not made (KeepStart), and one a node answers under another id is kept
// under that one too, or stopped, unless that id names a session the hub knows, when the start is refused with nothing
// kept (KeepAnswer).
// The book keeps each id for good: an id the hub gives names no other session, so nothing is guessed of the sessions a
// computer lists, and none of the owner's is ever read as a visitor's.

const startsKey = "assistant.larkx_dm_visitor_starts"

// ownersKey keeps the owner's book (ownerBook): what KeepAnswer goes by of the owner's starts and of the ids starts are
// given, saved as it changes, so a manager that restarts while an owner's start is under way still knows it is.
const ownersKey = "assistant.larkx_dm_owner_starts"

type visitorStarts struct {
	mu     sync.Mutex
	loaded bool
	book   map[string]string // the root of the visitor's tree, by session id
	read   bool              // the owner's book was read (readOwners)
	ownerBook
}

// ownerBook is what this manager knows of starts besides the visitors' book: the ids given to starts or answered by
// them (Given), the owner's starts sent and not answered yet (Owners, keyed up to Next), the sessions stopped as a
// visitor's start's answer while an owner's start was under way (Stopped), and the waiting rows whose first message's
// answer named the thread it began (Began, by machine/row: a message after it begins none, FirstMessage). Firsts are the
// first messages the hub sends to a waiting row that is not the owner's, by the key it names each by (OwnerForks).
type ownerBook struct {
	Given   map[string]time.Time `json:"given,omitempty"`
	Owners  map[int]ownerStart   `json:"owners,omitempty"`
	Next    int                  `json:"next,omitempty"`
	Stopped map[string]time.Time `json:"stopped,omitempty"`
	Began   map[string]time.Time `json:"began,omitempty"`

	Firsts map[assistantwire.StartKey]visitorFirst `json:"firsts,omitempty"`
}

// visitorFirst is a first message sent at At to a waiting row of a visitor's tree: the thread it begins is Root's.
type visitorFirst struct {
	Root string    `json:"root"`
	At   time.Time `json:"at"`
}

// ownerStart is an owner's start sent to Machine at At: one the hub sends for an app (Hub, under the key it names it by:
// Ref, none from an older hub), else the manager's own; Lost, one whose answer was lost: under way until
// ownerStartingFor, as it may be; Row, the waiting row whose first message it is (FirstMessage).
type ownerStart struct {
	Machine string                 `json:"machine"`
	At      time.Time              `json:"at"`
	Hub     bool                   `json:"hub,omitempty"`
	Ref     assistantwire.StartKey `json:"ref,omitempty"`
	Lost    bool                   `json:"lost,omitempty"`
	Row     string                 `json:"row,omitempty"`
}

// ownerLost is what an owner's start whose answer was lost answers (KeepStart's func): it stays under way.
const ownerLost = "\x00lost"

// givenFor is how long the id the hub gives a start (anyone's), or one any start is answered under, names that start:
// until its own records hold it. ownerStartingFor is how long an owner's start whose answer is never heard of is taken
// for one under way: the longest a start waits for its computer, and a message carrying out an engine switch may take
// to make its session (the hub's wait for it, the switch's own clock, then the node's look for a late Codex thread, one
// after another; archguard adds them up).
const givenFor, ownerStartingFor = 30 * time.Minute, 21 * time.Minute

// readOwners reads the owner's book into b once (b.mu held; with no store there is none), keeping what was noted while
// it could not be read.
func (b *visitorStarts) readOwners(h Host) error {
	if b.read || h == nil || h.Store() == nil {
		return nil
	}
	var saved ownerBook
	if _, err := h.Store().Setting(context.Background(), ownersKey, &saved); err != nil {
		return err
	}
	b.Next = max(b.Next, saved.Next)
	for k, o := range saved.Owners {
		if _, taken := b.Owners[k]; taken {
			b.Next++
			k = b.Next
		}
		made(&b.Owners)[k] = o
	}
	for _, m := range [][2]*map[string]time.Time{{&b.Given, &saved.Given}, {&b.Stopped, &saved.Stopped}, {&b.Began, &saved.Began}} {
		for id, at := range *m[1] {
			if at.After(made(m[0])[id]) {
				(*m[0])[id] = at
			}
		}
	}
	for key, first := range saved.Firsts {
		if _, noted := b.Firsts[key]; !noted {
			made(&b.Firsts)[key] = first
		}
	}
	b.read = true
	return nil
}

// owners applies change to the owner's book and saves what it changed, once the book was read: while it cannot be,
// memory alone holds the change (a restart meanwhile forgets it).
func (b *visitorStarts) owners(h Host, change func(now time.Time) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	if changed := change(time.Now()); err == nil && changed && b.read {
		err = h.Store().PutSetting(context.Background(), ownersKey, b.ownerBook)
	}
	if err != nil {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", err)
	}
}

// made is *m, made first when nil.
func made[K comparable, V any](m *map[K]V) map[K]V {
	if *m == nil {
		*m = map[K]V{}
	}
	return *m
}

// give notes id as given to a start now; gave says whether it was, within givenFor.
func (b *visitorStarts) give(h Host, id string) {
	b.owners(h, func(now time.Time) bool { return b.noteGiven(now, id) })
}

func (b *ownerBook) noteGiven(now time.Time, id string) bool {
	maps.DeleteFunc(made(&b.Given), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
	b.Given[id] = now
	return true
}

func (b *visitorStarts) gave(h Host, id string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	at, ok := b.Given[id]
	return ok && time.Since(at) <= givenFor, err
}

// ownerStarting notes o, an owner's start sent now, and answers its key.
func (b *visitorStarts) ownerStarting(h Host, o ownerStart) (key int) {
	b.owners(h, func(now time.Time) bool {
		b.prune(now)
		b.Next++
		o.At = now
		key, b.Owners[b.Next] = b.Next, o
		return true
	})
	return key
}

// first notes the hub's start key as the first message to a waiting row of root's; firstOf is that root, once ("" none).
func (b *visitorStarts) first(h Host, key assistantwire.StartKey, root string) {
	b.owners(h, func(now time.Time) bool {
		maps.DeleteFunc(made(&b.Firsts), func(_ assistantwire.StartKey, f visitorFirst) bool { return now.Sub(f.At) > ownerStartingFor })
		b.Firsts[key] = visitorFirst{root, now}
		return true
	})
}

func (b *visitorStarts) firstOf(h Host, key assistantwire.StartKey) (root string) {
	b.owners(h, func(time.Time) bool {
		root = b.Firsts[key].Root
		delete(b.Firsts, key)
		return root != ""
	})
	return root
}

// begun says whether machine's waiting row began its thread within givenFor (Began); not while the book cannot be read.
func (b *visitorStarts) begun(h Host, machine, row string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	at, ok := b.Began[machine+"/"+row]
	return err == nil && ok && time.Since(at) <= givenFor
}

// prune drops the owner's starts past ownerStartingFor, which are under way no more, and says whether there were any.
func (b *ownerBook) prune(now time.Time) bool {
	n := len(b.Owners)
	maps.DeleteFunc(made(&b.Owners), func(_ int, o ownerStart) bool { return now.Sub(o.At) > ownerStartingFor })
	return len(b.Owners) < n
}

// ownerAnswered is the owner's start which picks once those past ownerStartingFor are dropped (0, or one not under
// way: none) answered under session id ("" none): it is no longer under way, and id names it (give); ownerLost: its
// answer was lost, so it stays (and "" leaves it). It says whether id was stopped as a visitor's start's answer meanwhile.
func (b *visitorStarts) ownerAnswered(h Host, which func(now time.Time) int, id string) (stopped bool) {
	b.owners(h, func(now time.Time) bool {
		pruned := b.prune(now)
		key := which(now)
		if o, ok := b.Owners[key]; id == ownerLost || ok && id == "" && o.Lost {
			o.Lost = true
			if ok {
				b.Owners[key] = o
			}
			return ok || pruned
		}
		o, ended := b.Owners[key]
		delete(b.Owners, key)
		maps.DeleteFunc(made(&b.Began), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
		if ended && o.Row != "" && id != "" {
			b.Began[o.Machine+"/"+o.Row] = now // the row's thread: a message after it begins none
		}
		stopped = id != "" && !b.Stopped[id].IsZero() && now.Sub(b.Stopped[id]) <= givenFor
		return id != "" && b.noteGiven(now, id) || ended || pruned
	})
	return stopped
}

// hubStart is the key of the hub's start named ref on machine, answered under session id ("" none), 0 for none. An
// older hub names none (ref ""): its report is the one such start under way there, when it is the only one and id
// names no start yet (a second report of one start, a to-do's link after its start_ended, ends nothing), so it can be
// no other's; else none, and those stay under way until ownerStartingFor.
func (b *ownerBook) hubStart(now time.Time, machine string, ref assistantwire.StartKey, id string) int {
	key, n := 0, 0
	for k, o := range b.Owners {
		if o.Hub && o.Ref == ref && (ref != "" || o.Machine == machine) {
			key, n = k, n+1
		}
	}
	at, given := b.Given[id]
	return map[bool]int{true: key}[n == 1 && (ref != "" || id == "" || !given || now.Sub(at) > givenFor)]
}

// ownerUnderWay says whether an owner's start sent to machine has not answered yet, or why that cannot be told.
func (b *visitorStarts) ownerUnderWay(h Host, machine string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	return b.underWay(machine), err
}

func (b *ownerBook) underWay(machine string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(b.Owners)), func(o ownerStart) bool {
		return o.Machine == machine && time.Since(o.At) <= ownerStartingFor
	})
}

// wasStopped notes session as stopped now, a visitor's start's answer that could not be told from an owner's start's.
func (b *visitorStarts) wasStopped(h Host, session string) {
	b.owners(h, func(now time.Time) bool {
		maps.DeleteFunc(made(&b.Stopped), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
		b.Stopped[session] = now
		return true
	})
}

// KeepStart readies p, the request of method starting a session on machine (session.start; assistant.send of a new
// conversation), when root's tree makes it ("" none): it names the id the hub gives the session (session_id,
// new_session_id), kept as root's before the computer is asked, and answers the root it is kept under ("" none: no
// visitor's start). No start is refused for its runtime. One that may run under an id of its own (any agent but Claude
// Code, a runtime engine, or what runs says: the agent launcher runs on machine, the machine's engine, and whether the
// launch picks its own id there) is the visitor's by the id it answers under (KeepAnswer), so it is made only while such
// an answer can be told of (untold). Else, or when its record cannot be saved, it is refused with nothing started. A
// resume makes no session, and a guest's start is held by the guest's own record.
//
// While whose tree it is cannot be told (root Unsure: the books cannot be read), a start is refused with nothing
// started, wherever it comes from and an owner's too, until the books read again: made, it could be marked neither the
// visitor's nor the owner's.
//
// A visitor's start also takes what the hub knows of machine's sessions before it is sent (before: listed, noted,
// recorded), for its answer (KeepAnswer); while what its computer lists there, or its to-dos, cannot be read it is not
// sent. The id any start is given is noted too, so no visitor's start answered under another start's id is kept as theirs;
// and an owner's start (root "") is noted as under way on machine until it answers, under the id it answers (the func
// answered: KeepAnswer), or until the func is answered "" (its call returned: a start not sent, or answered).
func (s *Service) KeepStart(ctx context.Context, root, _, machine, method string, p map[string]any,
	runs func(ctx context.Context, machine, launcher string) (agent, engine string, ownID bool),
	before func(ctx context.Context, machine string) (func(id string) (bool, error), error)) (string, func(string) (bool, error), error) {
	key := map[bool]string{true: "new_session_id", false: "session_id"}[method == assistantwire.DeviceAssistantSend]
	if id, _ := p[key].(string); id != "" {
		s.starts.give(s.host, id)
	}
	if resume, _ := p["resume_session_id"].(string); resume != "" || p["guest"] != nil {
		return "", nil, nil
	} else if root == "" { // the owner's: under way on machine until it answers (KeepAnswer), or is not sent ("")
		k := s.starts.ownerStarting(s.host, ownerStart{Machine: machine})
		which := func(time.Time) int { return k }
		return "", func(id string) (bool, error) { return s.starts.ownerAnswered(s.host, which, id), nil }, nil
	} else if p == nil || root == Unsure {
		return "", nil, ErrOwnershipUnavailable
	}
	launcher, _ := p["launcher"].(string)
	kind, _ := p["agent_type"].(string)
	agent, engine, ownID := runs(ctx, machine, launcher)
	if host, _ := p["host"].(string); method != assistantwire.DeviceAssistantSend && proto.RuntimeEngine(cmp.Or(host, engine)) {
		launcher, ownID = cmp.Or(host, engine), true
	}
	kind = cmp.Or(kind, agent, launcher, "claude")
	known, err := before(ctx, machine)
	if err != nil {
		return "", nil, refusedFor(refusedSessions, "what the hub knows of the sessions on %s cannot be read (%v), so a session a visitor's start makes "+
			"there could not be told from one already there; nothing was started, try again shortly", machine, err)
	}
	id, _ := p[key].(string)
	if id == "" {
		id = s.nextSessionID()
	}
	if kind != "claude" || ownID {
		if err := s.untold(ctx, id, known); err != nil {
			return "", nil, refusedFor(refusedSessions, "nothing was started, try again shortly: %s may pick its own session id, and whether that is a "+
				"session already there cannot be told now (%v)", cmp.Or(launcher, kind), err)
		}
	}
	p[key] = id
	if delete(p, proto.VisitorRuntimeParam); kind != "claude" || ownID { // its computer must tell the session's tool requests (EndorseNodeCall)
		p[proto.VisitorRuntimeParam] = true
	}
	if err := s.keepStart(ctx, root, id); err != nil {
		return "", nil, refusedFor(refusedRecord, "a visitor's start is kept as theirs before it is made, and it could not be (%v); nothing was started", err)
	}
	return root, known, nil
}

// untold is why an answer under an id nothing knows (as id, one the hub gives a start) could not be told from a session
// already there, as KeepAnswer tells it (known, these books): a start answered so would be stopped and refused.
func (s *Service) untold(ctx context.Context, id string, known func(id string) (bool, error)) error {
	_, unknown := known(id)
	_, unkept := s.VisitorKept(ctx, id)
	_, ungiven := s.starts.gave(s.host, id)
	return errors.Join(unknown, unkept, ungiven)
}

// KeepAnswer is res and err, the answer to a start kept under root (KeepStart; "" none), once a session it names under
// another id than the one p gave it is kept as root's too, before the start's caller hears of it: a runtime that picks
// its own id answers so, and the session the start made is the visitor's whatever its id, also when its computer
// listed it, or the hub noted it, while the start was under way. That holds only for an id the hub did not know before
// the start was sent (known, KeepStart's before: a conversation's origin, a session the computer listed, main, the
// background supervisor, a meeting's room, an Agent's to-do or custody record; else these books: a full session, a
// kept start; or another start's id, given or answered): one it knew is someone else's, so the start is refused with
// nothing kept, nothing stopped and no answer (nil) for its caller to read an id from. One no record it read knows,
// while another cannot be read (known's error, or these books') or an owner's start on that computer has not answered
// yet (so it may be that one's), was not on its computer before the start: it is stopped, nothing kept, and the start
// refused; so is one that cannot be kept. A start that failed after it made a session (createdBy) names it the same way,
// and its error goes on to the caller once that session is kept.
//
// The answer to an owner's start (root "", known its KeepStart's) names that start from then on: its id is noted as
// given, and the start is no longer under way. One answered under a session larkx's books keep for a visitor, or one
// stopped as a visitor's start's answer while it was under way, is refused (nil): nothing of it is the owner's, start it
// again. One whose answer was lost stays under way until ownerStartingFor: it may be under way still.
func (s *Service) KeepAnswer(ctx context.Context, root, machine, method string, params any, res json.RawMessage, err error,
	known func(id string) (bool, error)) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	var a struct {
		ID      string `json:"session_id"`
		Session struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	given, _ := p[map[bool]string{true: "new_session_id", false: "session_id"}[method == assistantwire.DeviceAssistantSend]].(string)
	if re := (*rpc.Error)(nil); root == "" && known != nil && err != nil && (!errors.As(err, &re) || re.Code == proto.CodeStartOutcomeUnknown ||
		re.Message == rpc.ErrClosed.Error()) { // its answer lost (as agent_start tells: startResultUnknown)
		_, _ = known(ownerLost)
		return res, err
	} else if root == "" && known == nil {
		return res, err
	} else if root == "" {
		if err != nil || json.Unmarshal(res, &a) != nil {
			a.ID, a.Session.ID = "", ""
		}
		id := cmp.Or(a.Session.ID, a.ID)
		stopped, _ := known(id) // answered: no longer under way, and id names it
		if kept, _ := s.VisitorKept(ctx, id); id != "" && (stopped || kept != "") {
			s.host.Logf("larkx dm: an owner's start was answered as %s on %s, a visitor's start's (stopped: %v); refused", id, machine, stopped)
			return nil, refused("this start was answered under the session of a visitor's start on the same computer (%s), which "+
				"was %s; nothing of it is yours: start it again", id, map[bool]string{true: "stopped", false: "kept as theirs"}[stopped])
		}
		return res, err
	}
	answer := res
	if err != nil {
		answer = createdBy(err)
	}
	if json.Unmarshal(answer, &a) != nil || cmp.Or(a.Session.ID, a.ID, given) == given {
		return res, err
	}
	failed, id := err, cmp.Or(a.Session.ID, a.ID)
	kept, unread := s.VisitorKept(ctx, id)
	knew := known == nil
	if !knew {
		k, err := known(id)
		knew, unread = k, errors.Join(unread, err)
	}
	taken, err := s.starts.claim(ctx, s.host, root, machine, id, knew || kept != "" || unread != nil)
	if knew || kept != "" || taken {
		s.host.Logf("larkx dm: a visitor's start (%s) was answered as %s on %s, a session the hub knows; refused, nothing kept", root, id, machine)
		return nil, refusedFor(refusedAnswer, "a visitor's start was answered under another session id than the one it was given, which names a "+
			"session already known; nothing was kept as theirs or stopped")
	}
	if err = errors.Join(unread, err); err != nil {
		s.starts.wasStopped(s.host, id) // an owner's start answered under it later is refused
		if wh, ok := s.host.(WorkspaceHost); !ok || !wh.StopGuestSession(ctx, machine, id) {
			s.host.Logf("larkx dm: a visitor's start answered as %s on %s, which could not be told of or kept, or stopped: %v", id, machine, err)
		}
		return nil, refusedFor(refusedAnswer, "a visitor's start was answered under another session id than the one it was given, which could not be told of "+
			"or kept as theirs (%v); it was not on its computer before the start, which was asked to stop it", err)
	}
	return res, failed
}

// createdBy is what err, a start's, says of the session the start made before it failed (created, session_id: a desktop
// app made it, then its setup or first message failed), as its answer would name it; nil when it made none.
func createdBy(err error) json.RawMessage {
	var re *rpc.Error
	var made struct {
		Created bool `json:"created"`
	}
	if !errors.As(err, &re) || json.Unmarshal(re.Data, &made) != nil || !made.Created {
		return nil
	}
	return re.Data
}

// Carries is KeepAnswer's look at a computer's sessions as the hub lists them now (rows; read: whether they could be
// read whole, as its node sent them since it last connected) for a session id a start was answered under: whether its row carries on a conversation under other ids (the
// session an engine switch moves one to, EngineHistory; Aliases), so it is no session a start made, and why that
// cannot be told: the list cannot be read, or a switch to another engine waits there or is under way (the message
// that carries it out makes a session under an id its node picks, which a start's answer could not be told from).
func (*Service) Carries(rows []proto.Session, read bool) func(id string) (bool, error) {
	return func(id string) (carried bool, err error) {
		if !read {
			err = errors.New("its sessions could not be listed")
		}
		for _, r := range rows {
			if ps := r.SessionPending.PendingSwitchValue(); ps != nil && ps.Agent != "" {
				err = cmp.Or(err, errors.New("another start there had not answered yet"))
			}
			carried = carried || proto.SessionNamesID(r, id) && len(r.EngineHistory())+len(r.Aliases()) > 0
		}
		return carried, err
	}
}

// Starting notes the manager's call of method on machine, when it makes a session under an id its node picks outside
// the calls KeepStart reads (assistant.segment.prepare: a conversation's next segment), as a start under way there
// until it answers, as KeepStart notes the manager's own; the func it answers reads that answer as KeepAnswer does,
// once the call returns (a no-op for any other method).
func (s *Service) Starting(machine, method string) func(res *json.RawMessage, err *error) {
	if method != "assistant.segment.prepare" {
		return func(*json.RawMessage, *error) {}
	}
	_, answered, _ := s.KeepStart(context.Background(), "", "", machine, method, map[string]any{}, nil, nil)
	return func(res *json.RawMessage, err *error) {
		*res, *err = s.KeepAnswer(context.Background(), "", machine, method, nil, *res, *err, answered)
	}
}

// firstMessageMethods are the manager's node calls that send a session a message its node types in: session.send,
// session.send_once (the hub's once-only guard on it), and an A2A delivery (session.a2a.send, a2ahop: its node sends it
// as session.send once the session is idle, as a waiting row is). session.a2a.wake resumes a session stopped idle or
// for a restart, which a waiting row is not (its node refuses it), and begins no thread.
var firstMessageMethods = map[string]bool{assistantwire.DeviceSessionSend: true, assistantwire.DeviceSessionSendOnce: true, "session.a2a.send": true}

// FirstMessage is call(), the manager's own send of method on machine (params, read as StartRequest reads a start; a
// message: firstMessageMethods). One to a waiting row (listed: the row its computer lists under that id;
// proto.Session.AwaitingFirstMessage, a Codex opened with no first message) begins a thread under an id its node picks,
// so it is an owner's start under way there, as KeepStart notes the manager's own, whoever's conversation sends it (an
// A2A delivery too): until its answer names that thread, which names the start from then on (and the row's next message
// begins none: begun), or says nothing went in (sent_before: one sent before under its message id,
// hub/assistant_channels.go). Else (no thread named, an answer lost, or one that does not say nothing went in) the
// thread may come still, and it stays under way until ownerStartingFor. A thread named that was stopped as a visitor's
// start's answer meanwhile is logged: the message went in, so its caller keeps the answer. A row in a visitor's tree
// (visitor: whose tree a session is in) begins no owner's start: its thread is kept as that visitor's (keepBegun).
func (s *Service) FirstMessage(machine, method string, params any, listed func(machine, id string) (proto.Session, bool),
	visitor func(id string) string, call func() (json.RawMessage, error)) (json.RawMessage, error) {
	id := ""
	if firstMessageMethods[method] {
		id, _ = s.StartRequest(params, true)["session_id"].(string)
	}
	if id == "" {
		return call()
	} else if row, ok := listed(machine, id); !ok || !row.AwaitingFirstMessage || s.starts.begun(s.host, machine, id) {
		return call()
	}
	root, k := visitor(id), 0
	if root == "" {
		k = s.starts.ownerStarting(s.host, ownerStart{Machine: machine, Row: id})
	}
	res, err := call()
	var a struct {
		SentBefore bool `json:"sent_before"`
		Session    struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	thread := ownerLost
	if err != nil && callerror.A2ANoDelivery(err) {
		thread = ""
	} else if err == nil && json.Unmarshal(res, &a) == nil && (a.Session.ID != "" || a.SentBefore) {
		thread = a.Session.ID
	}
	if root != "" {
		if thread != ownerLost {
			s.keepBegun(machine, begunFrom(root, machine, id), thread)
		}
	} else if s.starts.ownerAnswered(s.host, func(time.Time) int { return k }, thread) && s.host != nil {
		s.host.Logf("larkx dm: a waiting Codex's first message began %s on %s, a visitor's start's answer stopped as theirs; start it again", thread, machine)
	}
	return res, err
}

// begunFrom is what the thread a first message to machine's waiting row begins is kept under: root, the visitor's tree
// the row is in, or, while that cannot be told (Unsure), the row it came from.
func begunFrom(root, machine, row string) string {
	if root == Unsure {
		return startedFrom + machine + "/" + row
	}
	return root
}

// keepBegun keeps thread ("" none), which a first message to a waiting row of a visitor's tree began on machine, as root's
// (begunFrom), or has it stopped when it cannot be: nothing else tells it from the owner's.
func (s *Service) keepBegun(machine, root, thread string) {
	if thread == "" || s.host == nil {
		return
	}
	if err := s.keepStart(context.Background(), root, thread); err != nil {
		wh, ok := s.host.(WorkspaceHost)
		stopped := ok && wh.StopGuestSession(context.Background(), machine, thread)
		s.host.Logf("larkx dm: thread %s on %s, begun by a message to a visitor's waiting row, could not be kept as theirs (stopped: %v): %v", thread, machine, stopped, err)
	}
}

// OwnerStarting notes p, a start the hub is about to send for an app (its params asked of this manager, under the key
// p.Start names it by; a resume makes no session), as an owner's start under way on its machine until the hub reports
// that start's end (OwnerStartEnded, OwnerLinked), or for ownerStartingFor when it does not (a background start's), as
// KeepStart notes the manager's own.
func (s *Service) OwnerStarting(p assistantwire.AgentStartParams) {
	if resume, _ := p.Params["resume_session_id"].(string); resume == "" && (p.Plan == nil || p.Plan.ResumeSessionID == "") {
		s.starts.ownerStarting(s.host, ownerStart{Machine: p.MachineID, Hub: true, Ref: p.Start})
	}
}

// OwnerForks is this manager's answer to the hub's agents.forks of p: whether a new session may carry p's session's
// conversation (root, the visitor's tree it is in: ""). A visitor's (or Unsure) waiting row still gets its first
// message, whose thread is kept as theirs once the hub reports it (OwnerStartEnded). One it lets the hub make
// (p.Start: a branch, a side chat, a cleared session, a switch's message, a plain message to a waiting row) is an
// owner's start under way on its machine until the hub reports that start's end (OwnerStartEnded), as OwnerStarting
// notes an app's. Only a waiting row's message (p.FirstMessage, as the hub says: none from an older hub) marks the row
// begun once its end names the thread, and only such a message to a row begun already is no start (it goes on to that
// thread). Any other start from the row, a clear or a switch's message to it included, makes a session of its own: it
// is noted, and marks nothing, whatever the row's first did.
func (s *Service) OwnerForks(p assistantwire.AgentForksParams, root string) bool {
	forks := root == ""
	if !forks && p.FirstMessage && p.Start != "" {
		s.starts.first(s.host, p.Start, begunFrom(root, p.MachineID, p.SessionID))
	} else if forks && p.Start != "" && !(p.FirstMessage && s.starts.begun(s.host, p.MachineID, p.SessionID)) {
		s.starts.ownerStarting(s.host, ownerStart{Machine: p.MachineID, Hub: true, Ref: p.Start, Row: map[bool]string{true: p.SessionID}[p.FirstMessage]})
	}
	return forks
}

// OwnerStartEnded is the hub's report of a start it sent (OwnerStarting, OwnerForks; a resume's made no session): the
// start it names (hubStart) is no more, and the session it answered under names it (KeepAnswer). One answered
// without saying its id (a to-do's start, or one through a manager that takes no agent_start_results) stays under way
// until its to-do's link names it (OwnerLinked), or for ownerStartingFor.
func (s *Service) OwnerStartEnded(r assistantwire.StartEnded) {
	id := ""
	if r.Result != nil {
		id = string(r.Result.SessionID)
	} else if r.Started != nil { // Claude's desktop app's
		id = string(r.Started.SessionID)
	}
	if root := s.starts.firstOf(s.host, r.Start); root != "" {
		s.keepBegun(r.MachineID, root, id)
	} else if r.SessionID == "" && (id != "" || r.Result != nil || !r.OK) {
		s.hubAnswered(r.MachineID, r.Start, id)
	}
}

// OwnerLinked is the hub's link of a to-do to a session: one an app's start for it made (Start, or Started from an
// older hub), which ends that start if its start_ended left it under way (hubStart: once only), or one its messages
// went to (the thread a waiting Codex's first message began, hub/send.go). Either names a start (KeepAnswer).
func (s *Service) OwnerLinked(p assistantwire.TodoLinkParams) {
	if p.SessionID != "" && (p.Started || p.Start != "") {
		s.hubAnswered(p.MachineID, p.Start, p.SessionID)
	} else if p.SessionID != "" {
		s.starts.give(s.host, p.SessionID)
	}
}

// hubAnswered is visitorStarts.ownerAnswered of the start the hub sent named ref (hubStart), logged when id names a
// session a visitor's start's answer was stopped as: the app shows that one.
func (s *Service) hubAnswered(machine string, ref assistantwire.StartKey, id string) {
	which := func(now time.Time) int { return s.starts.hubStart(now, machine, ref, id) }
	if stopped := s.starts.ownerAnswered(s.host, which, id); stopped && s.host != nil {
		s.host.Logf("larkx dm: an app's start was answered as %s on %s, a visitor's start's answer stopped as theirs; start it again", id, machine)
	}
}

// AdoptsOnlyByID says whether a start whose answer was lost is found on its computer only under expectID, the id the
// hub gave it (session_adopt.go): a visitor's start (kept as theirs before it is sent), or one while larkx's books
// cannot be read. No other session is guessed to be such a start's: one the owner started by hand in the same folder
// would be taken for the visitor's.
func (s *Service) AdoptsOnlyByID(ctx context.Context, expectID string) bool {
	kept, err := s.VisitorKept(ctx, expectID)
	return expectID != "" && (kept != "" || err != nil)
}

// StartRequest is params as KeepStart reads them: a map as it is; when start (a call starting a session: session.start,
// assistant.send) a typed request read as its node reads it, so that it says what it starts for as a map does (nil: one
// that cannot be read).
func (*Service) StartRequest(params any, start bool) map[string]any {
	p, ok := params.(map[string]any)
	if ok || !start || params == nil {
		return p
	}
	raw, err := json.Marshal(params)
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber() // as sent: a number keeps its digits
		err = d.Decode(&p)
	}
	return map[bool]map[string]any{true: p}[err == nil]
}

// ErrOwnershipUnavailable is returned when visitor-tree ownership cannot be verified (larkxdm.Unsure); callers
// should retry rather than marking an owner session as a visitor or running a visitor session unrestricted.
var ErrOwnershipUnavailable = &rpc.Error{
	Code:    "visitor_ownership_unavailable",
	Message: "session ownership could not be verified right now; please retry shortly",
	Data:    json.RawMessage(`{"retryable":true}`),
}

// ErrNodeNeedsVisitorUpdate is returned when a visitor-tree start or send targets a computer whose Persona build
// does not announce visitor_isolation_v1.
var ErrNodeNeedsVisitorUpdate = &rpc.Error{
	Code:    proto.CodeNodeOutdated,
	Message: "This computer's Persona needs an update to run visitor sessions.",
}

// EndorseNodeCall strips any caller-supplied visitor mark and attaches "visitor": true on every node start, send,
// resume, compact, or content-check RPC that is confirmed to belong to a private-DM visitor's tree (confirmed root
// non-empty and not Unsure). On session-creating or resume-starting calls, if ownership cannot be verified (Unsure), it
// refuses retryably with ErrOwnershipUnavailable rather than launching a visitor unrestricted or permanently marking an
// owner session as a visitor; a start KeepStart kept (kept) was told of there. On sends to an existing session, when
// ownership is Unsure it omits "visitor" (mirroring managerOriginDecision) so owner sends continue unmarked while
// existing visitor sessions stay protected by the node's persisted sticky mark.
// If the target computer does not support visitor isolation, or a start under an id its runtime may pick (KeepStart)
// without telling whose that session's tool requests are, it refuses with ErrNodeNeedsVisitorUpdate.
// Narrow guest conversations keep their own guest params and are left untouched.
func (s *Service) EndorseNodeCall(method string, params any, kept string, visitorOf func(id string) string, supports func(capability string) bool) (any, error) {
	if params == nil {
		return nil, nil
	}
	switch method {
	case "session.start", "session.start.work",
		assistantwire.DeviceAssistantSend, assistantwire.DeviceAssistantAnswerAgain,
		assistantwire.DeviceAssistantResumeTurn, assistantwire.DeviceAssistantCompact,
		"assistant.content", assistantwire.DeviceAssistantWarm, "assistant.segment.prepare",
		assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce,
		proto.MethodSessionSendUnseen, "session.a2a.send", "session.a2a.wake":
	default:
		return params, nil
	}
	p, isMap := params.(map[string]any)
	if isMap {
		delete(p, "visitor")
	}
	check := p
	if !isMap {
		check = s.StartRequest(params, true)
	}
	if check == nil || check["guest"] != nil {
		return params, nil
	}
	// Session-creating and resume-starting calls must refuse retryably on Unsure so a new visitor session never
	// starts unrestricted and an owner session is never marked as visitor. Existing-session sends omit "visitor" on
	// Unsure, relying on the node's persisted sticky Visitor mark for visitor sessions.
	refuseUnsure := method == "session.start" || method == "session.start.work" ||
		method == assistantwire.DeviceAssistantWarm || method == "assistant.segment.prepare" ||
		(method == assistantwire.DeviceAssistantSend && (stringField(check, "new_session_id") != "" || stringField(check, "session_id") == ""))
	visitor := false
	if kept != "" {
		visitor = true
	} else if visitorOf != nil {
		for _, key := range [3]string{"session_id", "resume_session_id", "new_session_id"} {
			if id, _ := check[key].(string); id != "" {
				root := visitorOf(id)
				if root == Unsure {
					if refuseUnsure {
						return params, ErrOwnershipUnavailable
					}
					return params, nil
				}
				if root != "" {
					visitor = true
					break
				}
			}
		}
	}
	if !visitor {
		return params, nil
	}
	runtime, _ := check[proto.VisitorRuntimeParam].(bool)
	if supports != nil && (!supports(nodeproto.VisitorIsolation) || runtime && !supports(nodeproto.VisitorRuntimeTools)) {
		return params, ErrNodeNeedsVisitorUpdate
	}
	check["visitor"] = true
	return check, nil
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// EndorseSendParams strips any caller-supplied visitor mark and attaches "visitor": true only when root is a
// confirmed visitor tree (non-empty and not Unsure). On Unsure it omits "visitor" (matching managerOriginDecision and
// TestGuestRecordUnreadable) so owner sessions are never marked as visitor while existing visitor sessions keep the
// node's persisted sticky isolation mark.
func EndorseSendParams(params map[string]any, root string) error {
	delete(params, "visitor")
	if root != "" && root != Unsure {
		params["visitor"] = true
	}
	return nil
}

// EndorseAgentResume strips any caller-supplied visitor mark on agents.start_params and attaches "visitor": true
// only when resuming a confirmed visitor-tree session. On Unsure it returns ErrOwnershipUnavailable.
func EndorseAgentResume(params map[string]any, resume string, visitorOf func(string) string) error {
	delete(params, "visitor")
	if resume != "" && visitorOf != nil {
		root := visitorOf(resume)
		if root == Unsure {
			return ErrOwnershipUnavailable
		}
		if root != "" {
			params["visitor"] = true
		}
	}
	return nil
}

// ValidateGuestTools validates guest.tools: one to maxTools trimmed non-empty unique names, each passing allowed.
func ValidateGuestTools(tools []string, maxTools int, allowed func(name string) bool) error {
	if len(tools) == 0 || len(tools) > maxTools {
		return fmt.Errorf("guest.tools: 1 to %d connector tools", maxTools)
	}
	seen := map[string]bool{}
	for i, name := range tools {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return fmt.Errorf("guest.tools[%d]: empty or repeated", i)
		}
		seen[name] = true
		if !allowed(name) {
			return fmt.Errorf("guest.tools[%d]: %q is not a connector's tool", i, name)
		}
		tools[i] = name
	}
	return nil
}

// RunStartGuest executes the private-DM visitor start sequence (full session or narrow guest with pre-registration,
// rollback on start error, and session-ID verification).
func RunStartGuest(fullSession bool, tools []string, startFull func() (string, error), register func([]string) error, startNarrow func([]string) (string, error), drop func(), expectID string) (string, error) {
	if fullSession {
		return startFull()
	}
	if len(tools) == 0 {
		tools = []string{ReplyTool}
	}
	if err := register(tools); err != nil {
		return "", err
	}
	sid, err := startNarrow(tools)
	if err != nil {
		drop()
		return "", err
	}
	if sid != expectID {
		return "", errors.New("guest session id changed")
	}
	return sid, nil
}

// SessionReusableCheck evaluates whether a visitor session may be reused given archive, deletion, and live state.
func SessionReusableCheck(archivedDirect, archivedEff, deleted bool, liveErr, missing, present, sessArchived, sessDeleted bool) bool {
	if archivedDirect || archivedEff || deleted {
		return false
	}
	return SessionLiveReusable(liveErr, missing, present, sessArchived, sessDeleted)
}

// refused is a start this book does not let be made: the request's fault, not its launcher's (startfailure counts a
// bad_request as the one attempt's).
func refused(format string, a ...any) error {
	return &rpc.Error{Code: "bad_request", Message: fmt.Sprintf(format, a...)}
}

// startedFrom marks a session kept while its tree could not be told: the rest is the session it came from. A thread begun
// then by a message to a waiting row is kept so (begunFrom), and the books hold older starts; a start is refused (KeepStart).
const startedFrom = "from:"

// VisitorKept is the root of the visitor's tree session is as larkx's books keep it (a full session: itself; one a
// visitor's start made: its root; one made while that could not be told: startedFrom and where it came from; "" none),
// or why they cannot be read. A confirmed entry already recorded in the visitor-starts book still holds even when the
// full-session table cannot be read right now.
func (s *Service) VisitorKept(ctx context.Context, session string) (string, error) {
	full, fullErr := s.FullSession(ctx, session)
	if fullErr == nil && full {
		return session, nil
	}
	if s.host == nil || s.host.Store() == nil { // no store, no book: nothing was kept (no visitor's start is made)
		return "", fullErr
	}
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return "", cmp.Or(fullErr, err)
	}
	if kept := b.book[session]; kept != "" {
		return kept, nil
	}
	return "", fullErr
}

// keepStart keeps session as root's for good; what is saved is what holds.
func (s *Service) keepStart(ctx context.Context, root, session string) error {
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil || b.book[session] == root {
		return err
	}
	return b.keep(ctx, s.host, root, session)
}

// keep writes session as root's; b.mu is held and the book read.
func (b *visitorStarts) keep(ctx context.Context, h Host, root, session string) error {
	before := b.book[session]
	b.book[session] = root
	err := h.Store().PutSetting(context.WithoutCancel(ctx), startsKey, b.book)
	if err != nil {
		if b.loaded, b.book[session] = false, before; before == "" { // read again; until then, as it was
			delete(b.book, session)
		}
	}
	return err
}

// claim keeps id, which a visitor's start on machine was answered under, as root's, unless it names a session another
// start has (taken: kept for any visitor, given to a start or answered by one). It is not kept either while an owner's
// start there has not answered yet, as it may be that one's (whose, the visitor is not told), while that or the books
// cannot be read (err), or when only asks says so. All of it is one step, so of two starts answered under one id, a
// visitor's or an owner's, one alone has it.
func (b *visitorStarts) claim(ctx context.Context, h Host, root, machine, id string, only bool) (taken bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err = errors.Join(b.load(ctx, h), b.readOwners(h))
	if at, given := b.Given[id]; b.book[id] != "" || given && time.Since(at) <= givenFor {
		return true, nil
	} else if err != nil || only {
		return false, err
	} else if b.underWay(machine) {
		return false, errors.New("another start there had not answered yet")
	}
	return false, b.keep(ctx, h, root, id)
}

// load reads the book once; b.mu is held. A failed read is tried again on the next.
func (b *visitorStarts) load(ctx context.Context, h Host) error {
	if b.loaded {
		return nil
	}
	if h == nil || h.Store() == nil {
		return errors.New("a visitor's starts are kept in the manager store, and there is none")
	}
	book := map[string]string{}
	if _, err := h.Store().Setting(ctx, startsKey, &book); err != nil {
		return err
	}
	if book == nil {
		book = map[string]string{}
	}
	b.book, b.loaded = book, true
	return nil
}
