package noderunner

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// A client whose control connection the host dropped goes on after the last output it returned, without a gap or a
// repeat, and its next input reaches the child once.
func TestClientAttachesAgain(t *testing.T) {
	m, done, _ := startHost(t, 0)
	c := dial(t, m, 0)
	const lines = 3000
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 1, Data: fmt.Appendf(nil, "burst:%d:%s\n", lines, filepath.Join(t.TempDir(), "written"))})
	if e := next(t, c); e.Seq != 1 {
		t.Fatalf("first output: %+v", e)
	}
	dial(t, m, 0) // the host keeps one controller, the last to attach: it drops c
	for i := 2; i <= lines; i++ {
		if e := next(t, c); e.Seq != uint64(i) || string(e.Data) != fmt.Sprintf("offline-%d", i-1) {
			t.Fatalf("output %d: %+v", i, e)
		}
	}
	for i := 2; i <= 3; i++ { // dropped twice: once more is allowed after an event
		send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: uint64(i), Data: fmt.Appendf(nil, "line%d\n", i)})
		if e := next(t, c); e.Seq != uint64(lines+i-1) || string(e.Data) != fmt.Sprintf("line%d", i) {
			t.Fatalf("output after input %d: %+v", i, e)
		}
		if i == 2 {
			dial(t, m, 0)
			c.scan.Scan() // the end of the dropped connection, which only a read shows
			if !c.reattach() {
				t.Fatal("did not attach a second time")
			}
		}
	}
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 4, Data: []byte("quit\n")})
	if e := next(t, c); e.Type != runnerproto.EventExit {
		t.Fatalf("exit: %+v", e)
	}
	waitExit(t, done)
	if e, err := c.Next(); err == nil {
		t.Fatalf("after the end: %+v", e)
	}
}

// A lost connection is the end for a client that was closed, that asked for a stop, or whose inputs are not exactly
// the ones the host wrote.
func TestClientDoesNotAttachAgain(t *testing.T) {
	for name, before := range map[string]func(t *testing.T, c, other *Client){
		"closed": func(t *testing.T, c, _ *Client) { c.Close() },
		"stopped": func(t *testing.T, c, _ *Client) {
			_ = c.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "term"})
		},
		"cache closed": func(t *testing.T, c, _ *Client) {
			_ = c.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: []byte(`{"action":"close"}`)})
		},
		"unnumbered input": func(t *testing.T, c, _ *Client) {
			_ = c.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("a\n")})
		},
		"input lost": func(t *testing.T, c, _ *Client) { c.inSeq++ },
		"input of another": func(t *testing.T, _, other *Client) {
			send(t, other, runnerproto.Request{Type: runnerproto.RequestInput, Seq: 1, Data: []byte("a\n")})
			next(t, other)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := startHost(t, 0)
			c := dial(t, m, 0)
			before(t, c, dial(t, m, 0))
			if e, err := c.Next(); err == nil {
				t.Fatalf("went on with %+v", e)
			}
		})
	}
}
