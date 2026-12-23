package assistantrecovery

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// recordedFallbackList is a Codex launcher list in the order of a recorded failure (#10277): the configured 1M model
// failed on a rate limit, and the next entries hold 131k (Codex counts 95% of it). The conversation's last request was
// 193,884 tokens.
func recordedFallbackList() (proto.LauncherModels, map[string]int) {
	list := proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
		{ID: "native-default", Default: true},
		{ID: "earlier-1m"},
		{ID: "earlier-272k"},
		{ID: "big-1m"},
		{ID: "small-131k"},
		{ID: "small-131k-fast"},
		{ID: "wide-2m"},
		{ID: "wide-2m-reasoning"},
	}}
	windows := map[string]int{
		"native-default": 1000000, "earlier-1m": 1000000, "earlier-272k": 272000, "big-1m": 1000000,
		"small-131k": 124518, "small-131k-fast": 124518, "wide-2m": 2000000, "wide-2m-reasoning": 2000000,
	}
	return list, windows
}

func TestNextModelSkipsAWindowTooSmallForTheConversation(t *testing.T) {
	list, windows := recordedFallbackList()
	fit := Fit{need: WindowNeed(193884), prefer: 1000000, windows: windows}
	if got, ok := NextModel(list, "big-1m", map[string]bool{"big-1m": true}, fit); !ok || got != "wide-2m" {
		t.Fatalf("selected %q %v, want wide-2m: the 131k entries cannot hold a 194k-token conversation", got, ok)
	}
	// Without the windows the order is the list's, as before: the next entry.
	if got, ok := NextModel(list, "big-1m", map[string]bool{"big-1m": true}, Fit{}); !ok || got != "small-131k" {
		t.Fatalf("with no windows known selected %q %v, want the next entry small-131k", got, ok)
	}
}

// The models before the failed one are tried too, after those following it (#10277).
func TestNextModelWrapsToTheModelsBeforeTheFailedOne(t *testing.T) {
	list, windows := recordedFallbackList()
	fit := Fit{need: WindowNeed(193884), prefer: 1000000, windows: windows}
	used := map[string]bool{"big-1m": true, "wide-2m": true, "wide-2m-reasoning": true}
	if got, ok := NextModel(list, "big-1m", used, fit); !ok || got != "earlier-1m" {
		t.Fatalf("selected %q %v, want earlier-1m from before the failed model", got, ok)
	}
	used["earlier-1m"] = true
	// No 1M model left: one that still holds the conversation, though smaller than the configured model's window.
	if got, ok := NextModel(list, "big-1m", used, fit); !ok || got != "earlier-272k" {
		t.Fatalf("selected %q %v, want earlier-272k", got, ok)
	}
	used["earlier-272k"] = true
	if got, ok := NextModel(list, "big-1m", used, fit); ok {
		t.Fatalf("selected %q, whose window cannot hold the conversation", got)
	}
}

// A model with at least the configured model's window comes before a smaller one that only holds the conversation.
func TestNextModelPrefersTheConfiguredWindow(t *testing.T) {
	list := proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
		{ID: "configured"}, {ID: "mid-400k"}, {ID: "unknown"}, {ID: "same-1m"},
	}}
	fit := Fit{need: WindowNeed(100000), prefer: 1000000,
		windows: map[string]int{"configured": 1000000, "mid-400k": 400000, "same-1m": 1000000}}
	if got, ok := NextModel(list, "configured", map[string]bool{"configured": true}, fit); !ok || got != "same-1m" {
		t.Fatalf("selected %q %v, want same-1m", got, ok)
	}
	// None as large: the list's order among those that hold it, a model whose window is not known included.
	fit.prefer = 2000000
	if got, ok := NextModel(list, "configured", map[string]bool{"configured": true}, fit); !ok || got != "mid-400k" {
		t.Fatalf("selected %q %v, want mid-400k", got, ok)
	}
	// Nothing known of the conversation: no window is too small.
	fit.need, fit.prefer = 0, 0
	fit.windows["mid-400k"] = 1000
	if got, ok := NextModel(list, "configured", map[string]bool{"configured": true}, fit); !ok || got != "mid-400k" {
		t.Fatalf("selected %q %v, want mid-400k", got, ok)
	}
}

// `codex debug models` renders the catalog on one line; a banner before it is read past. Each window is the part
// Codex lets a conversation fill: 131,072 at 95% is the 124,518 a turn on it reports.
func TestCodexWindows(t *testing.T) {
	out := []byte("welcome to the shell\n" +
		`{"models":[{"slug":"small","context_window":131072,"effective_context_window_percent":95},` +
		`{"slug":"big","context_window":1000000,"effective_context_window_percent":100},` +
		`{"slug":"plain","context_window":272000},{"slug":"none","context_window":null}]}` + "\n")
	got, err := CodexWindows(out)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"small": 124518, "big": 1000000, "plain": 272000}
	if len(got) != len(want) {
		t.Fatalf("windows %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("windows %v, want %v", got, want)
		}
	}
	if _, err := CodexWindows([]byte("error: unrecognized subcommand 'debug'\n")); err == nil {
		t.Fatal("a Codex without the subcommand gave windows")
	}
}

// Reproduces the managed gateway launcher catalog where every tier alias resolves to the same 1M model while
// message_start reports the bare id without [1m]: NextModel must skip all same-model aliases and pick only a
// genuinely distinct model (or stop if none exists).
func TestNextModelSkipsEntriesResolvingToSameGatewayModel(t *testing.T) {
	raw := proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
		{ID: "default", Default: true, Resolved: "claude-opus-5-5[1m]"},
		{ID: "opus", Resolved: "claude-opus-5-5[1m]"},
		{ID: "opus[1m]", Resolved: "claude-opus-5-5[1m]"},
		{ID: "sonnet", Resolved: "claude-opus-5-5[1m]"},
		{ID: "sonnet[1m]", Resolved: "claude-opus-5-5[1m]"},
		{ID: "haiku", Resolved: "claude-opus-5-5[1m]"},
		{ID: "opusplan"}, // empty Resolved, mapped by gateway claudeModelArg
		{ID: "claude-sonnet-5", Resolved: "claude-sonnet-5"},
	}}
	list := ResolveListModels(raw, func(id string) string {
		if IsTierAlias(id) {
			return "claude-opus-5-5[1m]"
		}
		return id
	})
	// message_start recorded bare replyModel without [1m].
	used := map[string]bool{"claude-opus-5-5": true}
	got, ok := NextModel(list, "claude-opus-5-5", used, Fit{})
	if !ok || got != "claude-sonnet-5" {
		t.Fatalf("NextModel = %q %v, want claude-sonnet-5 (skipping all same-model tier aliases)", got, ok)
	}
	MarkUsed(used, list, got)
	if again, ok := NextModel(list, got, used, Fit{}); ok {
		t.Fatalf("expected catalog exhaustion after distinct fallback, got %q", again)
	}

	// Catalog with only aliases pointing to the same gateway model: exhausted at once.
	sameOnly := proto.LauncherModels{Agent: "claude", Models: list.Models[:len(list.Models)-1]}
	if got, ok := NextModel(sameOnly, "claude-opus-5-5", map[string]bool{"claude-opus-5-5": true}, Fit{}); ok {
		t.Fatalf("same-model gateway catalog selected %q, want none", got)
	}
}

func TestNextModelTrimsOnlyWindowSuffix(t *testing.T) {
	m := func(id, res string) proto.AgentModel { return proto.AgentModel{ID: id, Resolved: res} }
	chain := func(models []proto.AgentModel, start string) []string {
		list := proto.LauncherModels{Models: models}
		used := map[string]bool{start: true}
		cur, got := start, []string{}
		for range 10 {
			next, ok := NextModel(list, cur, used, Fit{})
			if !ok {
				break
			}
			got = append(got, next)
			MarkUsed(used, list, next)
			cur = next
		}
		return got
	}
	for _, tc := range []struct {
		name   string
		start  string
		models []proto.AgentModel
		want   []string
	}{
		{
			name:   "bracketed non-window variants stay distinct",
			start:  "vendor/m[fast]",
			models: []proto.AgentModel{m("vendor/m[fast]", ""), m("vendor/m[deep]", ""), m("vendor/m", "")},
			want:   []string{"vendor/m[deep]", "vendor/m"},
		},
		{
			name:   "case-distinct model ids stay distinct",
			start:  "Model-A",
			models: []proto.AgentModel{m("Model-A", ""), m("model-a", "")},
			want:   []string{"model-a"},
		},
		{
			name:   "1m window suffix and bare id collapse",
			start:  "claude-x[1m]",
			models: []proto.AgentModel{m("claude-x[1m]", ""), m("claude-x", ""), m("b", "")},
			want:   []string{"b"},
		},
		{
			name:   "aliases resolving to 1m and bare collapse",
			start:  "opus",
			models: []proto.AgentModel{m("opus", "g[1m]"), m("sonnet", "g"), m("haiku", "h")},
			want:   []string{"haiku"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := chain(tc.models, tc.start)
			if len(got) != len(tc.want) {
				t.Fatalf("chain=%v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("chain=%v, want %v", got, tc.want)
				}
			}
		})
	}
	if got := DeclaredModelID("vendor/m[fast]"); got != "vendor/m[fast]" {
		t.Fatalf("DeclaredModelID stripped non-window bracket: %q", got)
	}
	if got := DeclaredModelID("Claude-Opus[1M]"); got != "claude-opus" {
		t.Fatalf("DeclaredModelID did not normalize 1m suffix: %q", got)
	}
}
