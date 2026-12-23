package larkxdm

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestRunStartGuest(t *testing.T) {
	t.Run("accepts matching session id without calling lookup or drop", func(t *testing.T) {
		dropped := false
		lookupCalled := false
		var registered []string
		sid, err := RunStartGuest(false, nil,
			func() (string, error) { t.Fatal("startFull should not be called"); return "", nil },
			func(tools []string) error { registered = slices.Clone(tools); return nil },
			func(tools []string) (string, error) { return "uuid-1", nil },
			func() { dropped = true },
			"mac", "user_1/chat_1", "uuid-1",
			func(string) (GuestSessionEntry, bool) { lookupCalled = true; return GuestSessionEntry{}, false },
		)
		if err != nil || sid != "uuid-1" {
			t.Fatalf("RunStartGuest = (%q, %v), want (uuid-1, nil)", sid, err)
		}
		if dropped || lookupCalled {
			t.Fatalf("dropped=%v lookupCalled=%v, want both false", dropped, lookupCalled)
		}
		if !slices.Equal(registered, []string{ReplyTool}) {
			t.Fatalf("registered tools = %v, want [%s]", registered, ReplyTool)
		}
	})

	t.Run("accepts verified adopted runtime session id", func(t *testing.T) {
		dropped := false
		wantTools := ReadOnlyToolNamesWithReply()
		book := map[string]GuestSessionEntry{
			"uuid-placeholder-1": {
				MachineID:      "mac",
				Kind:           GuestKind,
				LarkxDM:        "user_1/chat_1",
				RuntimeSession: "agy-guest-1",
				Tools:          wantTools,
			},
			"agy-guest-1": {
				MachineID: "mac",
				Kind:      GuestKind,
				LarkxDM:   "user_1/chat_1",
				Tools:     wantTools,
			},
		}
		sid, err := RunStartGuest(false, wantTools,
			func() (string, error) { t.Fatal("startFull should not be called"); return "", nil },
			func([]string) error { return nil },
			func([]string) (string, error) { return "agy-guest-1", nil },
			func() { dropped = true },
			"mac", "user_1/chat_1", "uuid-placeholder-1",
			func(id string) (GuestSessionEntry, bool) { e, ok := book[id]; return e, ok },
		)
		if err != nil || sid != "agy-guest-1" {
			t.Fatalf("RunStartGuest = (%q, %v), want (agy-guest-1, nil)", sid, err)
		}
		if dropped {
			t.Fatal("drop must not be called when runtime session id is adopted")
		}
	})

	t.Run("refuses unadopted mismatched session id and calls drop", func(t *testing.T) {
		dropped := false
		sid, err := RunStartGuest(false, []string{ReplyTool},
			func() (string, error) { return "", nil },
			func([]string) error { return nil },
			func([]string) (string, error) { return "agy-unadopted-1", nil },
			func() { dropped = true },
			"mac", "user_1/chat_1", "uuid-placeholder-2",
			func(string) (GuestSessionEntry, bool) { return GuestSessionEntry{}, false },
		)
		if err == nil || !strings.Contains(err.Error(), "guest session id changed") || sid != "" {
			t.Fatalf("RunStartGuest = (%q, %v), want empty sid and mismatch error", sid, err)
		}
		if !dropped {
			t.Fatal("drop must be called when mismatched session id is rejected")
		}
	})

	t.Run("refuses empty session id and calls drop", func(t *testing.T) {
		dropped := false
		sid, err := RunStartGuest(false, []string{ReplyTool},
			func() (string, error) { return "", nil },
			func([]string) error { return nil },
			func([]string) (string, error) { return "", nil },
			func() { dropped = true },
			"mac", "user_1/chat_1", "uuid-placeholder-3",
			nil,
		)
		if err == nil || !strings.Contains(err.Error(), "empty") || sid != "" {
			t.Fatalf("RunStartGuest = (%q, %v), want empty error", sid, err)
		}
		if !dropped {
			t.Fatal("drop must be called when startNarrow returns empty session id")
		}
	})

	t.Run("calls drop when startNarrow fails", func(t *testing.T) {
		dropped := false
		wantErr := errors.New("node start refused")
		_, err := RunStartGuest(false, []string{ReplyTool},
			func() (string, error) { return "", nil },
			func([]string) error { return nil },
			func([]string) (string, error) { return "", wantErr },
			func() { dropped = true },
			"mac", "user_1/chat_1", "uuid-placeholder-4",
			nil,
		)
		if !errors.Is(err, wantErr) || !dropped {
			t.Fatalf("err=%v dropped=%v, want %v and dropped=true", err, dropped, wantErr)
		}
	})
}

func TestGuestRuntimeAdoptedAndKnowsGuestSession(t *testing.T) {
	tools := ReadOnlyToolNamesWithReply()
	book := map[string]GuestSessionEntry{
		"uuid-ph": {
			MachineID:      "mac",
			Kind:           GuestKind,
			LarkxDM:        "user_1/chat_1",
			RuntimeSession: "agy-rt-1",
			Tools:          tools,
		},
		"agy-rt-1": {
			MachineID: "mac",
			Kind:      GuestKind,
			LarkxDM:   "user_1/chat_1",
			Tools:     tools,
		},
		"uuid-old": {
			MachineID:      "mac",
			Kind:           GuestKind,
			LarkxDM:        "user_1/chat_1",
			RuntimeSession: "agy-old",
			Tools:          tools,
		},
		"agy-old": {
			MachineID: "mac",
			Kind:      GuestKind,
			LarkxDM:   "user_1/chat_1",
			Tools:     tools,
		},
	}
	lookup := func(id string) (GuestSessionEntry, bool) {
		e, ok := book[id]
		return e, ok
	}

	// GuestRuntimeAdopted checks both sides + machine + key + exact allowlist.
	if !GuestRuntimeAdopted("mac", "user_1/chat_1", "uuid-ph", "agy-rt-1", tools, lookup) {
		t.Fatal("GuestRuntimeAdopted returned false for valid adopted pair")
	}
	if GuestRuntimeAdopted("other-mac", "user_1/chat_1", "uuid-ph", "agy-rt-1", tools, lookup) {
		t.Fatal("GuestRuntimeAdopted must reject wrong machine")
	}
	if GuestRuntimeAdopted("mac", "user_2/chat_1", "uuid-ph", "agy-rt-1", tools, lookup) {
		t.Fatal("GuestRuntimeAdopted must reject wrong DM key")
	}
	if GuestRuntimeAdopted("mac", "user_1/chat_1", "uuid-ph", "agy-rt-1", []string{ReplyTool}, lookup) {
		t.Fatal("GuestRuntimeAdopted must reject allowlist mismatch")
	}
	if GuestRuntimeAdopted("mac", "user_1/chat_1", "uuid-ph", "agy-missing", tools, lookup) {
		t.Fatal("GuestRuntimeAdopted must reject missing runtime mirror")
	}

	// KnowsGuestSession matches exact, placeholder->runtime, and runtime<-placeholder.
	if !KnowsGuestSession("user_1/chat_1", "agy-rt-1", "agy-rt-1", lookup) {
		t.Fatal("exact match failed")
	}
	if !KnowsGuestSession("user_1/chat_1", "uuid-ph", "agy-rt-1", lookup) {
		t.Fatal("placeholder->runtime match failed")
	}
	if !KnowsGuestSession("user_1/chat_1", "agy-rt-1", "uuid-ph", lookup) {
		t.Fatal("runtime<-placeholder match failed")
	}

	// Superseded pair, wrong DM key, and empty IDs must be rejected.
	if KnowsGuestSession("user_1/chat_1", "agy-rt-1", "uuid-old", lookup) {
		t.Fatal("superseded placeholder must not match active runtime session")
	}
	if KnowsGuestSession("user_1/chat_1", "agy-rt-1", "agy-old", lookup) {
		t.Fatal("superseded runtime must not match active runtime session")
	}
	if KnowsGuestSession("user_2/chat_1", "agy-rt-1", "uuid-ph", lookup) {
		t.Fatal("wrong DM key must not match")
	}
	if KnowsGuestSession("user_1/chat_1", "", "", lookup) {
		t.Fatal("empty session IDs must not match")
	}
}
