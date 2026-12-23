package nodekit

import (
	"sync"
	"testing"
	"time"
)

// Closing twice, or from many goroutines at once, is one close; a nil DoneOnce never reports done and Close on it is a
// no-op (#39315's stdout EOF signal, which a node test reached twice: "close of closed channel").
func TestDoneOnceClosesOnce(t *testing.T) {
	d := NewDoneOnce()
	select {
	case <-d.Done():
		t.Fatal("done before Close")
	default:
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); d.Close() }()
	}
	wg.Wait()
	d.Close()
	select {
	case <-d.Done():
	default:
		t.Fatal("not done after Close")
	}
	var none *DoneOnce
	none.Close()
	select {
	case <-none.Done():
		t.Fatal("a nil DoneOnce reported done")
	case <-time.After(10 * time.Millisecond):
	}
}
