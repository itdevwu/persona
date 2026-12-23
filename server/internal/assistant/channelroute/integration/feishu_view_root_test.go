//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const botStateKey = "bots.feishu.state"

func needsLarkLayer(t *testing.T) {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the lark module is not in this build")
	}
}

// seedBotThreads writes the chat state an older manager or a hand-written row could have kept: one entry per message
// the bot posted, each bound to the conversation it answers.
func seedBotThreads(t *testing.T, store *platformtest.MemStore, threads map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"threads": threads})
	if err != nil {
		t.Fatal(err)
	}
	store.SetRaw(botStateKey, raw)
}

func agentThread(kind, machine, session, title string, at time.Time) map[string]any {
	row := map[string]any{
		"target": map[string]any{"kind": kind, "machine_id": machine, "session_id": session},
		"title":  title,
	}
	if !at.IsZero() {
		row["at"] = at.UTC().Format(time.RFC3339Nano)
	}
	return row
}

func TestFeishuViewListsEachAgentOnce(t *testing.T) {
	needsLarkLayer(t)
	hub := &channelHub{}
	store := &platformtest.MemStore{}
	t0 := time.Now().UTC().Add(-time.Hour)
	seedBotThreads(t, store, map[string]any{
		"om_agents":    agentThread("agent", "server", "agent01", "old name · server", t0),
		"om_progress1": agentThread("agent", "server", "agent01", "fix the login · server", t0.Add(time.Hour)),
		"om_answer1":   agentThread("agent", "server", "agent01", "fix the login · server", t0.Add(2*time.Hour)),
		"om_second":    agentThread("agent", "server", "agent02", "run the tests · server", t0.Add(3*time.Hour)),
		"om_third":     agentThread("agent", "server", "agent03", "write the report · server", t0.Add(4*time.Hour)),
		"om_persona":   agentThread("persona", "server", "m1", "Main chat", t0.Add(5*time.Hour)),
	})
	s := newChannelServiceWithStore(t, hub, store)
	ctx := context.Background()

	want := []assistant.FeishuAgent{
		{Title: "write the report · server", MachineID: "server", SessionID: "agent03"},
		{Title: "run the tests · server", MachineID: "server", SessionID: "agent02"},
		{Title: "fix the login · server", MachineID: "server", SessionID: "agent01"},
	}
	for i := 0; i < 10; i++ {
		v := s.FeishuView(ctx)
		if len(v.Agents) != len(want) {
			t.Fatalf("load %d: agents = %+v, want one row for each of the three Agents", i, v.Agents)
		}
		for j, a := range v.Agents {
			if a != want[j] {
				t.Fatalf("load %d: agents = %+v, want %+v", i, v.Agents, want)
			}
		}
	}
}

func TestFeishuViewOrdersRowsWithoutATime(t *testing.T) {
	needsLarkLayer(t)
	hub := &channelHub{}
	store := &platformtest.MemStore{}
	threads := map[string]any{}
	for _, id := range []string{"agent02", "agent01", "agent03"} {
		threads["om_"+id] = agentThread("agent", "server", id, id+" · server", time.Time{})
	}
	seedBotThreads(t, store, threads)
	s := newChannelServiceWithStore(t, hub, store)
	ctx := context.Background()

	for i := 0; i < 10; i++ {
		v := s.FeishuView(ctx)
		if len(v.Agents) != 3 || v.Agents[0].SessionID != "agent01" || v.Agents[1].SessionID != "agent02" || v.Agents[2].SessionID != "agent03" {
			t.Fatalf("load %d: agents = %+v, want agent01, agent02, agent03 every time", i, v.Agents)
		}
	}
}
