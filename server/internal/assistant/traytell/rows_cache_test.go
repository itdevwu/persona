package traytell

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCachedRowsUsesGenerationAsInvalidation(t *testing.T) {
	owner, calls := &struct{}{}, &atomic.Int64{}
	title := "first"
	makeRows := func() []assistantwire.TrayTodo {
		calls.Add(1)
		return []assistantwire.TrayTodo{{ID: "t1", Title: title}}
	}
	first := CachedRows(owner, 1, makeRows)
	second := CachedRows(owner, 2, makeRows)
	if got := first(); len(got) != 1 || got[0].Title != "first" || len(first()) != 1 || calls.Load() != 1 {
		t.Fatalf("same generation builds = %d, got = %+v", calls.Load(), got)
	}
	title = "second"
	if got := first(); len(got) != 1 || got[0].Title != "first" {
		t.Fatal("same-generation read did not retain its snapshot")
	}
	if got := second(); len(got) != 1 || got[0].Title != "second" || calls.Load() != 2 {
		t.Fatalf("new generation = %+v, builds %d", got, calls.Load())
	}
}

func benchmarkTrayRows(n int) []assistantwire.TrayTodo {
	rows := make([]assistantwire.TrayTodo, n)
	for i := range rows {
		rows[i] = assistantwire.TrayTodo{
			ID:     wireids.TodoID(fmt.Sprintf("todo-%04d", i)),
			Title:  "historical work",
			Agents: []assistantwire.TrayAgent{},
		}
	}
	return rows
}

func BenchmarkRows5000Cached(b *testing.B) {
	owner, rows := &struct{}{}, benchmarkTrayRows(5000)
	read := CachedRows(owner, 1, func() []assistantwire.TrayTodo { return rows })
	read()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if len(read()) == 0 {
			b.Fatal("empty rows")
		}
	}
}

func BenchmarkRows5000Direct(b *testing.B) {
	rows := benchmarkTrayRows(5000)
	b.ReportAllocs()
	for b.Loop() {
		out := append([]assistantwire.TrayTodo(nil), rows...)
		if len(out) == 0 {
			b.Fatal("empty rows")
		}
	}
}
