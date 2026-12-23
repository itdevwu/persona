package upgrade

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestHealthClaimedCandidateStartupIsTerminal(t *testing.T) {
	track := db.ManagerMigrationTrack()
	policy := db.CurrentCompatibility(track)
	r := HubMigrationRegistry()
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "health-authority-claimed"}},
		{{Generation: 2, Unit: "manager-cutover"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err != nil {
			t.Fatalf("known Health claim %+v rejected: %v", receipts, err)
		}
	}
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "forged"}},
		{{Generation: 2, Unit: "unknown"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err == nil {
			t.Fatalf("unknown receipt set %+v accepted", receipts)
		}
	}
}
