package nodekit

import "sync"

// DoneOnce is a channel that closes once, however many times Close is called and from however many goroutines: an
// end that more than one reader may reach (#39315's Claude stdout EOF, which a test can also reach by feeding a
// started process lines of its own). Its methods take a nil *DoneOnce as never done: Close does nothing and Done is a
// nil channel, which blocks a select's case as a nil chan did before.
type DoneOnce struct {
	once sync.Once
	ch   chan struct{}
}

// NewDoneOnce returns a DoneOnce that is not done yet.
func NewDoneOnce() *DoneOnce { return &DoneOnce{ch: make(chan struct{})} }

// Close marks it done; calls after the first do nothing.
func (d *DoneOnce) Close() {
	if d == nil {
		return
	}
	d.once.Do(func() { close(d.ch) })
}

// Done is closed once Close has been called; nil (never ready) for a nil *DoneOnce.
func (d *DoneOnce) Done() <-chan struct{} {
	if d == nil {
		return nil
	}
	return d.ch
}
