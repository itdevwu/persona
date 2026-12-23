package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

func newModuleRecordFixture(t *testing.T, d *DB, managerID, moduleID string) *recordFixtureSpace {
	t.Helper()
	scope := extension.ModuleRecordScope(managerID, moduleID, []string{"entries", "atomic"})
	fixture := &recordFixtureSpace{scope: scope, spaceID: moduleRecordSpaceID(scope)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = d.pool.Exec(ctx, `DELETE FROM extension_record_batches WHERE space_id=$1`, fixture.spaceID)
		_, _ = d.pool.Exec(ctx, `DELETE FROM extension_record_heads WHERE space_id=$1`, fixture.spaceID)
		_, _ = d.pool.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE id=$1`, fixture.spaceID)
	})
	return fixture
}

func TestModuleRecordSpacesCommitScanAndIsolate(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	first := newModuleRecordFixture(t, d, "manager-a", "module-a")
	otherModule := newModuleRecordFixture(t, d, "manager-a", "module-b")
	otherManager := newModuleRecordFixture(t, d, "manager-b", "module-a")

	empty, err := d.ExtensionRecordsGet(ctx, first.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"missing"},
	})
	if err != nil || empty.HighSeq != 0 || !empty.Results[0].Key.Valid() || empty.Results[0].Found {
		t.Fatalf("empty module get: %+v %v", empty, err)
	}

	committed := mustCommitRecords(t, d, first, nil,
		recordPut("entries", "a", 0, []byte{0x10}, []byte("one")),
		recordPut("entries", "b", 0, []byte{0x20}, []byte("two")),
		recordPut("entries", "c", 0, []byte{0x30}, []byte("three")))
	if len(committed.Heads) != 1 || committed.Heads[0].HighSeq != 3 {
		t.Fatalf("commit: %+v", committed)
	}

	page, err := d.ExtensionRecordsScan(ctx, first.scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSortAsc, Limit: 1,
	})
	if err != nil || len(page.Records) != 1 || page.Records[0].Key != "a" || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("first page: %+v %v", page, err)
	}
	second, err := d.ExtensionRecordsScan(ctx, first.scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSortAsc, Limit: 2, Cursor: page.NextCursor,
	})
	if err != nil || len(second.Records) != 2 || second.Records[0].Key != "b" || second.Records[1].Key != "c" || second.HasMore {
		t.Fatalf("second page: %+v %v", second, err)
	}

	for name, scope := range map[string]extension.StorageScope{
		"other module":  otherModule.scope,
		"other manager": otherManager.scope,
	} {
		get, err := d.ExtensionRecordsGet(ctx, scope, extension.RecordGetQuery{
			Collection: "entries", Keys: []extension.RecordLogicalKey{"a"},
		})
		if err != nil || get.HighSeq != 0 || get.Results[0].Found {
			t.Fatalf("%s saw module-a/manager-a records: %+v %v", name, get, err)
		}
	}

	var plugin *string
	var retained bool
	if err := d.pool.QueryRow(ctx, `SELECT plugin,retained FROM extension_storage_spaces WHERE id=$1`, first.spaceID).Scan(&plugin, &retained); err != nil {
		t.Fatal(err)
	}
	if plugin != nil || retained {
		t.Fatalf("module space plugin=%v retained=%v, want NULL/false", plugin, retained)
	}
}

func TestModuleRecordOptimisticConflictRollsBackWholeBatch(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	fixture := newModuleRecordFixture(t, d, "manager-a", "atomic")
	mustCommitRecords(t, d, fixture, nil,
		recordPut("atomic", "stable", 0, []byte{1}, []byte("original")))

	_, err := sendRecordParts(ctx, d, fixture.scope, planRecords(t, nil,
		recordPut("atomic", "new", 0, []byte{2}, []byte("must-not-commit")),
		recordPut("atomic", "stable", 99, []byte{1}, []byte("stale"))))
	if !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("stale batch error = %v, want conflict", err)
	}

	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "atomic", Keys: []extension.RecordLogicalKey{"new", "stable"},
	})
	if err != nil || get.HighSeq != 1 || len(get.Results) != 2 {
		t.Fatalf("get after conflict: %+v %v", get, err)
	}
	if get.Results[0].Found || !get.Results[1].Found || string(get.Results[1].Record.Data) != "original" {
		t.Fatalf("conflict partially committed: %+v", get.Results)
	}

	updated := mustCommitRecords(t, d, fixture, []extension.RecordGuard{recordGuard("atomic", 1)},
		recordPut("atomic", "stable", 1, []byte{1}, []byte("updated")))
	if updated.Heads[0].HighSeq != 2 || updated.Heads[0].Changed != 1 {
		t.Fatalf("update head: %+v", updated.Heads[0])
	}
	removed := mustCommitRecords(t, d, fixture, []extension.RecordGuard{recordGuard("atomic", 2)},
		recordRemove("atomic", "stable", 2))
	if removed.Heads[0].HighSeq != 3 || removed.Heads[0].Changed != 1 {
		t.Fatalf("remove head: %+v", removed.Heads[0])
	}
}

func TestModuleRecordScopeRequiresManagerAndGrant(t *testing.T) {
	scope := extension.ModuleRecordScope("manager-a", "module-a", []string{"entries"})
	if err := validateRecordScope(scope); err != nil {
		t.Fatalf("valid module scope: %v", err)
	}
	scope.ManagerID = ""
	if err := validateRecordScope(scope); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatalf("empty manager error = %v", err)
	}
	scope = extension.ModuleRecordScope("manager-a", "module-a", nil)
	scope.Granted = nil
	if err := validateRecordScope(scope); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatalf("nil grant error = %v", err)
	}
}
