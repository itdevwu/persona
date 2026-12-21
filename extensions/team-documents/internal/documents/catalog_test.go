package documents

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func approvedFixture() Revision {
	r := fixtureMemberRevision("approved bytes\n")
	at := time.Date(2026, 4, 2, 12, 30, 0, 0, time.FixedZone("+02", 7200))
	r.ApprovedBy, r.ApprovedAt = "lead", &at
	return r
}

func memberServer(t *testing.T, reply func(http.ResponseWriter, *http.Request)) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+fixtureMemberToken() || r.Header.Get("Cookie") != "" {
			t.Error("unexpected method or member credentials")
		}
		reply(w, r)
	}))
	t.Cleanup(s.Close)
	c, err := NewClient(s.URL+"/team", fixtureMemberToken())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogAndHistoryOnlyFetchPinnedContentOnRequest(t *testing.T) {
	r := approvedFixture()
	a := r.Approval()
	var reads atomic.Int32
	c := memberServer(t, func(w http.ResponseWriter, req *http.Request) {
		const base = "/team/v1/projects/p/documents"
		switch req.RequestURI {
		case base + "?after=abc":
			_ = json.NewEncoder(w).Encode(Page{Items: []Approval{a}, Next: "doc"})
		case base + "/doc/approvals?before=3":
			_ = json.NewEncoder(w).Encode(Page{Items: []Approval{a}})
		case base + "/doc/revisions/1", base + "/doc/approved":
			reads.Add(1)
			_ = json.NewEncoder(w).Encode(r)
		default:
			t.Errorf("unexpected URL: %s", req.RequestURI)
		}
	})
	pg, err := c.Catalog(t.Context(), "p", "abc")
	if err != nil || len(pg.Items) != 1 || pg.Items[0] != a || pg.Next != "doc" {
		t.Fatalf("catalog: %+v %v", pg, err)
	}
	history, err := c.History(t.Context(), "p", "doc", "3")
	if err != nil || len(history.Items) != 1 || history.Items[0] != a || reads.Load() != 0 {
		t.Fatalf("history: %+v %v", history, err)
	}
	pinned, err := c.Pinned(t.Context(), history.Items[0])
	if err != nil || pinned.Content != r.Content || pinned.Approval() != a {
		t.Fatalf("pinned: %v", err)
	}
	latest, err := c.Latest(t.Context(), "p", "doc")
	if err != nil || latest.Approval() != a || reads.Load() != 2 {
		t.Fatalf("latest: %v", err)
	}
}

func TestInvalidApprovalPages(t *testing.T) {
	a := approvedFixture().Approval()
	b := a
	b.Number = 2
	marshal := func(p Page) string { v, _ := json.Marshal(p); return string(v) }
	first := marshal(Page{Items: []Approval{a}})
	long := make([]Approval, 101)
	for i := range long {
		long[i] = a
		long[i].Number = int64(len(long) - i)
	}
	for _, tc := range []struct {
		name, raw string
		history   bool
	}{
		{"no items", `{}`, false},
		{"null items", `{"items":null}`, false},
		{"orphan cursor", `{"items":[],"next":"doc"}`, false},
		{"foreign project", strings.Replace(first, `"project":"p"`, `"project":"q"`, 1), false},
		{"foreign document", strings.Replace(first, `"document":"doc"`, `"document":"other"`, 1), true},
		{"embedded content", strings.Replace(first, `"author":`, `"content":"private","author":`, 1), true},
		{"invalid digest", strings.Replace(first, a.SHA256, "none", 1), true},
		{"no approval", strings.Replace(first, `"lead"`, `""`, 1), true},
		{"bad time", strings.Replace(first, `2026-04`, `2026-99`, 1), true},
		{"invalid number", strings.Replace(first, `"revision":1`, `"revision":0`, 1), true},
		{"duplicate document", marshal(Page{Items: []Approval{a, b}}), false},
		{"increasing history", marshal(Page{Items: []Approval{a, b}}), true},
		{"wrong history cursor", marshal(Page{Items: []Approval{b, a}, Next: "2"}), true},
		{"wrong document cursor", marshal(Page{Items: []Approval{a}, Next: "def"}), false},
		{"too many", marshal(Page{Items: long}), true},
		{"oversize", first + strings.Repeat(" ", catalogBytes), false},
		{"invalid utf8", strings.Replace(first, "doc\"", "\xff\"", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := memberServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.raw)) })
			var err error
			if tc.history {
				_, err = c.History(t.Context(), "p", "doc", "")
			} else {
				_, err = c.Catalog(t.Context(), "p", "")
			}
			if !errors.Is(err, ErrReceipt) {
				t.Fatalf("wanted invalid receipt, got %v", err)
			}
		})
	}
}

func TestRejectBadOrNonAdvancingCursors(t *testing.T) {
	var calls atomic.Int32
	c := memberServer(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(Page{Items: []Approval{approvedFixture().Approval()}})
	})
	for _, cursor := range []string{"0", "-1", "1&limit=5", "01", "99999999999999999999"} {
		if _, err := c.History(t.Context(), "p", "doc", cursor); err == nil {
			t.Fatal("invalid history cursor")
		}
	}
	if _, err := c.Catalog(t.Context(), "p", "../"); err == nil || calls.Load() != 0 {
		t.Fatal("invalid cursor left the client")
	}
	if _, err := c.Catalog(t.Context(), "p", "doc"); err == nil {
		t.Fatal("document cursor repeated")
	}
	if _, err := c.History(t.Context(), "p", "doc", "1"); err == nil {
		t.Fatal("revision cursor repeated")
	}
}

func TestPinnedRejectsDraftAndChangedProvenance(t *testing.T) {
	r := approvedFixture()
	c := memberServer(t, func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(r) })
	a := r.Approval()
	for _, change := range []func(*Approval){
		func(a *Approval) { a.Author = "other" }, func(a *Approval) { a.ApprovedBy = "other" },
		func(a *Approval) { a.ApprovedAt = a.ApprovedAt.Add(time.Second) }, func(a *Approval) { a.SHA256 = strings.Repeat("0", 64) },
		func(a *Approval) { a.Number++ }, func(a *Approval) { a.Project = "other" }, func(a *Approval) { a.Document = "other" },
	} {
		changed := a
		change(&changed)
		if _, err := c.Pinned(t.Context(), changed); !errors.Is(err, ErrReceipt) {
			t.Fatal("accepted changed approval")
		}
	}
	c = memberServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(fixtureMemberRevision(r.Content))
	})
	if _, err := c.Pinned(t.Context(), a); !errors.Is(err, ErrReceipt) {
		t.Fatal("accepted unapproved version")
	}
	if _, err := c.Latest(t.Context(), "p", "doc"); !errors.Is(err, ErrReceipt) {
		t.Fatal("accepted latest draft")
	}
}
