package orchestrator_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStoreRestoresAgyIdentityOrigin(t *testing.T) {
	st := orchestrator.NewStore(t.TempDir())
	now := time.Now().UTC()
	const source = "runtime:agy:one"
	accounts := map[string]proto.UsageNodeAccount{source: {
		UsageAccount: proto.UsageAccount{Provider: "agy", SampledAt: now, Name: "One"},
		SourceKey:    source, AccountKey: "one",
	}}
	check := func(inferred bool) {
		t.Helper()
		got := st.Restore(now)
		if got.BuiltinAgyInferred != inferred || got.Accounts[source].AccountKey != "one" {
			t.Fatalf("want inferred=%v with account preserved, got %+v", inferred, got)
		}
	}
	legacy, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteAtomic(st.Path, legacy); err != nil {
		t.Fatal(err)
	}
	check(true)
	for _, inferred := range []bool{false, true} {
		if err := st.WriteWithAgyOrigin(accounts, inferred); err != nil {
			t.Fatal(err)
		}
		check(inferred)
	}
}
