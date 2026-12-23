package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type recordFixtureSpace struct {
	row     extension.Record
	scope   extension.StorageScope
	spaceID string
}

func newRecordFixtureSpace(t *testing.T, d *DB, id string) *recordFixtureSpace {
	t.Helper()
	ctx := t.Context()
	row, scope := storageFixture(t, d, id)
	cleanupStorageFixture(t, d, id)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM extension_record_batches WHERE space_id IN
			(SELECT id FROM extension_storage_spaces WHERE extension_key=$1)`, id)
		_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM extension_record_heads WHERE space_id IN
			(SELECT id FROM extension_storage_spaces WHERE extension_key=$1)`, id)
	})
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("ready")); err != nil {
		t.Fatal(err)
	}
	scope.Start = false
	var spaceID string
	if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2`,
		row.StorageKey(), row.InstalledAt).Scan(&spaceID); err != nil {
		t.Fatal(err)
	}
	return &recordFixtureSpace{row: row, scope: scope, spaceID: spaceID}
}

func recordPut(collection, key string, expected int64, sortKey, data []byte) extension.RecordOperation {
	return extension.RecordOperation{
		Op: extension.RecordOpPut, Collection: extension.RecordCollection(collection), Key: extension.RecordLogicalKey(key),
		Expected: extension.RecordRevision(expected), SortKey: sortKey, Data: data,
	}
}

func recordCheck(collection, key string, expected int64) extension.RecordOperation {
	return extension.RecordOperation{
		Op: extension.RecordOpCheck, Collection: extension.RecordCollection(collection), Key: extension.RecordLogicalKey(key),
		Expected: extension.RecordRevision(expected),
	}
}

func recordRemove(collection, key string, expected int64) extension.RecordOperation {
	return extension.RecordOperation{
		Op: extension.RecordOpRemove, Collection: extension.RecordCollection(collection), Key: extension.RecordLogicalKey(key),
		Expected: extension.RecordRevision(expected),
	}
}

func recordGuard(collection string, high int64) extension.RecordGuard {
	return extension.RecordGuard{Collection: extension.RecordCollection(collection), ExpectedHighSeq: extension.RecordSequence(high)}
}

func planRecords(t *testing.T, guards []extension.RecordGuard, ops ...extension.RecordOperation) *storage.PlannedRecordBatch {
	t.Helper()
	plan, err := storage.PlanRecordBatch(storage.NewRequestID(time.Now()), guards, ops)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func sendRecordParts(ctx context.Context, d *DB, scope extension.StorageScope, plan *storage.PlannedRecordBatch) (extension.RecordCommitResult, error) {
	var result extension.RecordCommitResult
	for i := 0; i < plan.PartCount; i++ {
		req, err := plan.Part(i)
		if err != nil {
			return result, err
		}
		result, err = d.ExtensionRecordsCommitPart(ctx, scope, req)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

func mustCommitRecords(t *testing.T, d *DB, fixture *recordFixtureSpace, guards []extension.RecordGuard, ops ...extension.RecordOperation) extension.RecordCommitResult {
	t.Helper()
	result, err := sendRecordParts(t.Context(), d, fixture.scope, planRecords(t, guards, ops...))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestExtensionStorageSpaceIDPinsInstallationGeneration(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-space-id")
	id, found, err := d.ExtensionStorageSpaceID(t.Context(), fixture.row.StorageKey(), fixture.row.InstalledAt)
	if err != nil || !found || id != fixture.spaceID {
		t.Fatalf("space id = %q, found=%v, err=%v; want %q", id, found, err, fixture.spaceID)
	}
	stale := fixture.row.InstalledAt.Add(time.Microsecond)
	if id, found, err := d.ExtensionStorageSpaceID(t.Context(), fixture.row.StorageKey(), stale); err != nil || found || id != "" {
		t.Fatalf("stale generation: id=%q found=%v err=%v", id, found, err)
	}
}

func TestExtensionRecordsCommitGetAndScan(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-basic")
	ctx := t.Context()

	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"missing"},
	})
	if err != nil || get.HighSeq != 0 || get.Consumed != 1 || len(get.Results) != 1 || get.Results[0].Found {
		t.Fatalf("empty get: %+v %v", get, err)
	}

	first := mustCommitRecords(t, d, fixture, nil,
		recordPut("entries", "b", 0, []byte{0x20}, []byte("two")),
		recordPut("entries", "a", 0, []byte{0x10}, []byte("one")))
	if first.State != extension.RecordCommitCommitted || first.NextPart != 1 || len(first.Heads) != 1 {
		t.Fatalf("first commit: %+v", first)
	}
	if head := first.Heads[0]; head.HighSeq != 2 || head.FirstSeq != 1 || head.Changed != 2 {
		t.Fatalf("first head: %+v", head)
	}

	get, err = d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"a", "missing", "b"},
	})
	if err != nil || get.HighSeq != 2 || get.Consumed != 3 || len(get.Results) != 3 {
		t.Fatalf("get: %+v %v", get, err)
	}
	if !get.Results[0].Found || string(get.Results[0].Record.Data) != "one" || get.Results[0].Record.Seq != 2 ||
		get.Results[1].Found || !get.Results[2].Found || string(get.Results[2].Record.Data) != "two" || get.Results[2].Record.Seq != 1 {
		t.Fatalf("get order/content: %+v", get.Results)
	}

	page, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSortAsc, Limit: 1,
	})
	if err != nil || len(page.Records) != 1 || page.Records[0].Key != "a" || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("first sort page: %+v %v", page, err)
	}
	second, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSortAsc, Limit: 1, Cursor: page.NextCursor,
	})
	if err != nil || len(second.Records) != 1 || second.Records[0].Key != "b" || second.HasMore || second.NextCursor != "" {
		t.Fatalf("second sort page: %+v %v", second, err)
	}

	update := mustCommitRecords(t, d, fixture, nil,
		recordPut("entries", "a", 2, []byte{0x10}, []byte("updated")))
	if update.Heads[0].HighSeq != 3 || update.Heads[0].FirstSeq != 3 || update.Heads[0].Changed != 1 {
		t.Fatalf("update head: %+v", update.Heads[0])
	}
	noop := mustCommitRecords(t, d, fixture, nil,
		recordPut("entries", "a", 3, []byte{0x10}, []byte("updated")))
	if noop.Heads[0].HighSeq != 3 || noop.Heads[0].Changed != 0 || noop.Heads[0].FirstSeq != 0 {
		t.Fatalf("noop consumed a sequence: %+v", noop.Heads[0])
	}

	seq, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSeqAsc, Limit: 10,
	})
	if err != nil || seq.HighSeq != 3 || len(seq.Records) != 2 || seq.Records[0].Key != "b" || seq.Records[0].Seq != 1 ||
		seq.Records[1].Key != "a" || seq.Records[1].Seq != 3 {
		t.Fatalf("seq scan: %+v %v", seq, err)
	}

	if _, err := sendRecordParts(ctx, d, fixture.scope, planRecords(t,
		[]extension.RecordGuard{recordGuard("entries", 2)},
		recordCheck("entries", "a", 3))); !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("stale guard admitted: %v", err)
	}
	removed := mustCommitRecords(t, d, fixture, []extension.RecordGuard{recordGuard("entries", 3)},
		recordRemove("entries", "b", 1))
	if removed.Heads[0].HighSeq != 4 || removed.Heads[0].Changed != 1 {
		t.Fatalf("remove head: %+v", removed.Heads[0])
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Collections != 1 || usage.Rows != 1 || usage.UsedBytes <= 0 {
		t.Fatalf("usage after remove: %+v %v", usage, err)
	}
}

func TestExtensionRecordsScopeAndRunFence(t *testing.T) {
	d := open(t)
	first := newRecordFixtureSpace(t, d, "fixture-records-scope-a")
	second := newRecordFixtureSpace(t, d, "fixture-records-scope-b")
	ctx := t.Context()
	mustCommitRecords(t, d, first, nil, recordPut("private", "a", 0, []byte{1}, []byte("secret")))

	get, err := d.ExtensionRecordsGet(ctx, second.scope, extension.RecordGetQuery{
		Collection: "private", Keys: []extension.RecordLogicalKey{"a"},
	})
	if err != nil || len(get.Results) != 1 || get.Results[0].Found || get.HighSeq != 0 {
		t.Fatalf("other installation saw records: %+v %v", get, err)
	}

	for name, mutate := range map[string]func(*extension.StorageScope){
		"public ID": func(s *extension.StorageScope) { s.PublicID = "forged" },
		"epoch":     func(s *extension.StorageScope) { s.InstalledAt = s.InstalledAt.Add(time.Second) },
		"revision":  func(s *extension.StorageScope) { s.UpdatedAt = s.UpdatedAt.Add(time.Second) },
		"grant":     func(s *extension.StorageScope) { s.Granted = &extension.StoragePermission{Keys: []string{"other"}} },
		"owner":     func(s *extension.StorageScope) { s.Owner = true },
		"start":     func(s *extension.StorageScope) { s.Start = true },
	} {
		t.Run(name, func(t *testing.T) {
			wrong := first.scope
			mutate(&wrong)
			if _, err := d.ExtensionRecordsGet(ctx, wrong, extension.RecordGetQuery{
				Collection: "private", Keys: []extension.RecordLogicalKey{"a"},
			}); err == nil {
				t.Fatal("invalid scope admitted read")
			}
			req, err := planRecords(t, nil, recordPut("private", "write", 0, []byte{1}, []byte("x"))).Part(0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.ExtensionRecordsCommitPart(ctx, wrong, req); err == nil {
				t.Fatal("invalid scope admitted write")
			}
		})
	}

	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET enabled=false WHERE id=$1`, first.row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExtensionRecordsGet(ctx, first.scope, extension.RecordGetQuery{
		Collection: "private", Keys: []extension.RecordLogicalKey{"a"},
	}); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("disabled installation read: %v", err)
	}
	req, _ := planRecords(t, nil, recordPut("private", "disabled-write", 0, []byte{1}, []byte("x"))).Part(0)
	if _, err := d.ExtensionRecordsCommitPart(ctx, first.scope, req); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("disabled installation write: %v", err)
	}
}

func TestExtensionRecordsSeparateManagerDatabases(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const id = "fixture-records-two-managers"
	otherURL := migratedDatabase(t, ManagerSet)
	other, err := Open(ctx, otherURL, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	otherRow, otherScope := storageFixture(t, other, id)
	cleanupStorageFixture(t, other, otherRow.ID)
	if _, err := other.ExtensionStorage(ctx, otherScope, fixtureInitial(), fixtureStorageUpdate("other-manager")); err != nil {
		t.Fatal(err)
	}
	otherScope.Start = false
	otherPlan, err := storage.PlanRecordBatch(storage.NewRequestID(time.Now()), nil,
		[]extension.RecordOperation{recordPut("managers", "other", 0, []byte{1}, []byte("other"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sendRecordParts(ctx, other, otherScope, otherPlan); err != nil {
		t.Fatal(err)
	}

	main := newRecordFixtureSpace(t, d, id)
	mustCommitRecords(t, d, main, nil, recordPut("managers", "main", 0, []byte{1}, []byte("main")))
	otherGet, err := other.ExtensionRecordsGet(ctx, otherScope, extension.RecordGetQuery{
		Collection: "managers", Keys: []extension.RecordLogicalKey{"other", "main"},
	})
	if err != nil || !otherGet.Results[0].Found || otherGet.Results[1].Found {
		t.Fatalf("other manager visibility: %+v %v", otherGet, err)
	}
	mainGet, err := d.ExtensionRecordsGet(ctx, main.scope, extension.RecordGetQuery{
		Collection: "managers", Keys: []extension.RecordLogicalKey{"other", "main"},
	})
	if err != nil || mainGet.Results[0].Found || !mainGet.Results[1].Found {
		t.Fatalf("main manager visibility: %+v %v", mainGet, err)
	}
}

func TestExtensionRecordsConcurrentCASHasOneWinner(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-cas")
	ctx := t.Context()
	mustCommitRecords(t, d, fixture, nil, recordPut("entries", "same", 0, []byte{1}, []byte("initial")))

	const contenders = 2
	plans := make([]*storage.PlannedRecordBatch, contenders)
	for i := 0; i < contenders; i++ {
		plans[i] = planRecords(t, nil, recordPut("entries", "same", 1, []byte{1}, []byte(fmt.Sprintf("winner-%d", i))))
	}
	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, err := sendRecordParts(ctx, d, fixture.scope, plans[index])
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	successes, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, extension.ErrRecordConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Rows != 1 {
		t.Fatalf("rows after CAS race: %+v %v", usage, err)
	}
	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"same"},
	})
	if err != nil || !get.Results[0].Found || get.HighSeq != 2 || get.Results[0].Record.Seq != 2 {
		t.Fatalf("winner state: %+v %v", get, err)
	}
}

func TestExtensionRecordsPaginationBoundariesAndSnapshotRules(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-pages")
	ctx := t.Context()

	ops := make([]extension.RecordOperation, 12)
	want := make([]string, 12)
	for i := range ops {
		key := fmt.Sprintf("k%02d", i)
		ops[i] = recordPut("page", key, 0, []byte{byte(i % 4)}, []byte(key))
		want[i] = key
	}
	mustCommitRecords(t, d, fixture, nil, ops...)
	sort.Slice(want, func(i, j int) bool {
		si, _ := strconv.Atoi(want[i][1:])
		sj, _ := strconv.Atoi(want[j][1:])
		if si%4 != sj%4 {
			return si%4 < sj%4
		}
		return want[i] < want[j]
	})

	var got []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("pagination did not terminate")
		}
		page, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
			Collection: "page", Order: extension.RecordScanSortAsc, Limit: 3, Cursor: cursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range page.Records {
			got = append(got, string(record.Key))
		}
		if !page.HasMore {
			break
		}
		if len(page.Records) != 3 || page.NextCursor == "" {
			t.Fatalf("full page lacks continuation: %+v", page)
		}
		cursor = page.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Fatalf("keyset order/omissions: got %v want %v", got, want)
	}
	descending, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "page", Order: extension.RecordScanSortDesc, Limit: 100,
	})
	if err != nil || len(descending.Records) != len(want) {
		t.Fatalf("descending scan: %+v %v", descending, err)
	}
	for i, record := range descending.Records {
		if string(record.Key) != want[len(want)-1-i] {
			t.Fatalf("descending order at %d: %s", i, record.Key)
		}
	}

	bounded, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "page", Order: extension.RecordScanSortAsc, Limit: 100,
		Lower: []byte{1}, Upper: []byte{3},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range bounded.Records {
		if record.SortKey[0] < 1 || record.SortKey[0] >= 3 {
			t.Fatalf("record outside [lower,upper): %+v", record)
		}
	}
	if len(bounded.Records) != 6 {
		t.Fatalf("half-open boundary returned %d records, want 6", len(bounded.Records))
	}

	first, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "page", Order: extension.RecordScanSortAsc, Limit: 2,
	})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first stale-snapshot page: %+v %v", first, err)
	}
	mustCommitRecords(t, d, fixture, nil, recordPut("page", "new", 0, []byte{9}, []byte("new")))
	if _, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "page", Order: extension.RecordScanSortAsc, Limit: 2, Cursor: first.NextCursor,
	}); !errors.Is(err, extension.ErrRecordCursor) {
		t.Fatalf("sort cursor survived high-water change: %v", err)
	}
	tampered := []byte(first.NextCursor)
	tampered[0] ^= 1
	if _, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "page", Order: extension.RecordScanSortAsc, Limit: 2, Cursor: string(tampered),
	}); !errors.Is(err, extension.ErrRecordCursor) {
		t.Fatalf("tampered cursor accepted: %v", err)
	}
	if _, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "other", Order: extension.RecordScanSortAsc, Limit: 2, Cursor: first.NextCursor,
	}); !errors.Is(err, extension.ErrRecordCursor) {
		t.Fatalf("cross-query cursor accepted: %v", err)
	}

	inc := make([]extension.RecordOperation, 6)
	for i := range inc {
		inc[i] = recordPut("inc", fmt.Sprintf("i%d", i), 0, []byte{byte(i)}, []byte("v"))
	}
	mustCommitRecords(t, d, fixture, nil, inc...)
	seqFirst, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
		Collection: "inc", Order: extension.RecordScanSeqAsc, Limit: 2,
	})
	if err != nil || seqFirst.HighSeq != 6 || len(seqFirst.Records) != 2 || seqFirst.NextCursor == "" {
		t.Fatalf("first seq page: %+v %v", seqFirst, err)
	}
	mustCommitRecords(t, d, fixture, nil,
		recordPut("inc", "i0", 1, []byte{0}, []byte("moved")),
		recordPut("inc", "i6", 0, []byte{6}, []byte("new")))
	seenSeq := map[extension.RecordSequence]bool{}
	cursor = seqFirst.NextCursor
	for {
		page, err := d.ExtensionRecordsScan(ctx, fixture.scope, extension.RecordScanQuery{
			Collection: "inc", Order: extension.RecordScanSeqAsc, Limit: 2, Cursor: cursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if page.HighSeq != 6 {
			t.Fatalf("incremental round high water moved to %d", page.HighSeq)
		}
		for _, record := range page.Records {
			if record.Seq > 6 || seenSeq[record.Seq] {
				t.Fatalf("incremental page revisited or crossed first high water: %+v", record)
			}
			seenSeq[record.Seq] = true
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	for seq := extension.RecordSequence(3); seq <= 6; seq++ {
		if !seenSeq[seq] {
			t.Fatalf("missing unchanged sequence %d after concurrent update", seq)
		}
	}
}

func TestExtensionRecordsChunkedAtomicReplayAndRunFence(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-chunks")
	ctx := t.Context()
	ops := make([]extension.RecordOperation, 129)
	for i := range ops {
		ops[i] = recordPut("chunked", fmt.Sprintf("k%03d", i), 0, []byte{byte(i)}, bytes.Repeat([]byte{'x'}, 64))
	}
	plan := planRecords(t, nil, ops...)
	if plan.PartCount != 2 {
		t.Fatalf("part count=%d, want 2", plan.PartCount)
	}
	firstReq, _ := plan.Part(0)
	progress, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, firstReq)
	if err != nil || progress.State != extension.RecordCommitStaging || progress.NextPart != 1 {
		t.Fatalf("first part: %+v %v", progress, err)
	}
	var records, parts, heads int
	if err := d.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM extension_records r JOIN extension_record_heads h ON h.space_id=r.space_id AND h.collection=r.collection
		 WHERE r.space_id=$1 AND r.collection='chunked'),
		(SELECT count(*) FROM extension_record_parts WHERE space_id=$1),
		(SELECT count(*) FROM extension_record_heads WHERE space_id=$1 AND collection='chunked')`,
		fixture.spaceID).Scan(&records, &parts, &heads); err != nil {
		t.Fatal(err)
	}
	if records != 0 || parts != 1 || heads != 0 {
		t.Fatalf("staging visible: records=%d parts=%d heads=%d", records, parts, heads)
	}
	retry, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, firstReq)
	if err != nil || retry.NextPart != 1 {
		t.Fatalf("part retry: %+v %v", retry, err)
	}
	altered := firstReq
	altered.Body = append([]byte(nil), firstReq.Body...)
	altered.Body[len(altered.Body)-1] ^= 1
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, altered); !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("different part content accepted: %v", err)
	}

	other := connectTestDB(t)
	get, err := other.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "chunked", Keys: []extension.RecordLogicalKey{"k000"},
	})
	if err != nil || get.Results[0].Found || get.HighSeq != 0 {
		t.Fatalf("staged data visible after pool restart: %+v %v", get, err)
	}
	finalReq, _ := plan.Part(1)
	committed, err := other.ExtensionRecordsCommitPart(ctx, fixture.scope, finalReq)
	if err != nil || committed.State != extension.RecordCommitCommitted || len(committed.Heads) != 1 ||
		committed.Heads[0].HighSeq != 129 || committed.Heads[0].Changed != 129 {
		t.Fatalf("final commit: %+v %v", committed, err)
	}
	before, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, finalReq)
	if err != nil || !reflect.DeepEqual(replayed, committed) {
		t.Fatalf("lost-response replay: %+v vs %+v: %v", replayed, committed, err)
	}
	tamperedGuards := finalReq
	tamperedGuards.Guards = []extension.RecordGuard{recordGuard("chunked", 999)}
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, tamperedGuards); !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("committed replay accepted modified guards: %v", err)
	}
	after, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || after.UsedBytes != before.UsedBytes || after.Rows != before.Rows || after.StagingBatches != 0 {
		t.Fatalf("replay changed usage: before=%+v after=%+v err=%v", before, after, err)
	}

	fencedOps := make([]extension.RecordOperation, 129)
	for i := range fencedOps {
		fencedOps[i] = recordPut("fenced", fmt.Sprintf("old-run-%03d", i), 0, []byte{1}, []byte("x"))
	}
	fencedPlan := planRecords(t, nil, fencedOps...)
	fencedReq, _ := fencedPlan.Part(0)
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, fencedReq); err != nil {
		t.Fatal(err)
	}
	newRun := fixture.scope
	newRun.Start = true
	newRun.Run = "replacement-run"
	if _, err := d.ExtensionStorage(ctx, newRun, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	newRun.Start = false
	oldRun := fixture.scope
	if _, err := d.ExtensionRecordsCommitPart(ctx, oldRun, fencedReq); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("old run continued its batch: %v", err)
	}
	get, err = d.ExtensionRecordsGet(ctx, newRun, extension.RecordGetQuery{
		Collection: "fenced", Keys: []extension.RecordLogicalKey{"old-run-000"},
	})
	if err != nil || get.Results[0].Found {
		t.Fatalf("fenced staging became visible: %+v %v", get, err)
	}
}

func TestExtensionRecordsCheckOnlyDoesNotMaterializeHead(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-check-only-head")
	ctx := t.Context()
	result := mustCommitRecords(t, d, fixture,
		[]extension.RecordGuard{recordGuard("phantom", 0)},
		recordCheck("phantom", "missing", 0))
	if len(result.Heads) != 1 || result.Heads[0].HighSeq != 0 || result.Heads[0].Changed != 0 {
		t.Fatalf("check-only result: %+v", result.Heads)
	}
	var heads int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_record_heads WHERE space_id=$1`,
		fixture.spaceID).Scan(&heads); err != nil {
		t.Fatal(err)
	}
	if heads != 0 {
		t.Fatalf("check-only batch materialized %d empty heads", heads)
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Collections != 0 || usage.Rows != 0 {
		t.Fatalf("empty usage after check-only: %+v %v", usage, err)
	}
	tx, err := d.beginStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	present, err := extensionRecordsPresentTx(ctx, tx, fixture.spaceID, d.recordNow())
	_ = tx.Rollback(ctx)
	if err != nil || present {
		t.Fatalf("check-only space considered occupied: present=%v err=%v", present, err)
	}

	mustCommitRecords(t, d, fixture, nil, recordPut("phantom", "created", 0, []byte{1}, []byte("v")))
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_record_heads WHERE space_id=$1 AND collection='phantom'`,
		fixture.spaceID).Scan(&heads); err != nil || heads != 1 {
		t.Fatalf("real write did not create exactly one head: %d %v", heads, err)
	}
}

func TestExtensionRecordsRollbackAndNoopDoNotConsumeSeq(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-rollback")
	ctx := t.Context()
	mustCommitRecords(t, d, fixture, nil, recordPut("entries", "a", 0, []byte{1}, []byte("one")))

	bad := planRecords(t, nil,
		recordPut("entries", "new", 0, []byte{2}, []byte("new")),
		recordPut("entries", "a", 99, []byte{1}, []byte("bad-cas")))
	if _, err := sendRecordParts(ctx, d, fixture.scope, bad); !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("bad CAS batch: %v", err)
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Rows != 1 {
		t.Fatalf("failed batch partially wrote: %+v %v", usage, err)
	}
	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"a", "new"},
	})
	if err != nil || get.HighSeq != 1 || get.Results[1].Found {
		t.Fatalf("rollback moved high water: %+v %v", get, err)
	}

	check := mustCommitRecords(t, d, fixture, nil, recordCheck("entries", "a", 1))
	if check.Heads[0].HighSeq != 1 || check.Heads[0].Changed != 0 {
		t.Fatalf("check consumed sequence: %+v", check.Heads[0])
	}
	removed := mustCommitRecords(t, d, fixture, nil, recordRemove("entries", "a", 1))
	if removed.Heads[0].HighSeq != 2 {
		t.Fatalf("remove high=%d", removed.Heads[0].HighSeq)
	}
	if _, err := sendRecordParts(ctx, d, fixture.scope, planRecords(t, nil,
		recordRemove("entries", "a", 1))); !errors.Is(err, extension.ErrRecordConflict) {
		t.Fatalf("duplicate remove admitted: %v", err)
	}
	get, err = d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"a"},
	})
	if err != nil || get.HighSeq != 2 {
		t.Fatalf("failed duplicate remove consumed sequence: %+v %v", get, err)
	}
}

func TestExtensionRecordsConcurrentCommitsUseContiguousSequences(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-seq-order")
	ctx := t.Context()
	const count = 8
	plans := make([]*storage.PlannedRecordBatch, count)
	for i := range plans {
		plans[i] = planRecords(t, nil, recordPut("ordered", fmt.Sprintf("k%d", i), 0, []byte{byte(i)}, []byte("v")))
	}
	var wg sync.WaitGroup
	results := make(chan extension.RecordCommitResult, count)
	errs := make(chan error, count)
	for i := range plans {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			result, err := sendRecordParts(ctx, d, fixture.scope, plans[index])
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	firstSeqs := make([]int64, 0, count)
	for result := range results {
		firstSeqs = append(firstSeqs, int64(result.Heads[0].FirstSeq))
	}
	slices.Sort(firstSeqs)
	for i, seq := range firstSeqs {
		if seq != int64(i+1) {
			t.Fatalf("first sequences %v are not 1..%d", firstSeqs, count)
		}
	}
	rows, err := d.pool.Query(ctx, `SELECT seq FROM extension_records WHERE space_id=$1 AND collection='ordered' ORDER BY seq`, fixture.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seqs) != count {
		t.Fatalf("stored %d records", len(seqs))
	}
	for i, seq := range seqs {
		if seq != int64(i+1) {
			t.Fatalf("stored sequences %v not contiguous", seqs)
		}
	}
}

func TestExtensionRecords5000Items24MiB(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-large-batch")
	ctx := t.Context()
	const count = 5000
	payload := bytes.Repeat([]byte{0x5a}, 5034)
	ops := make([]extension.RecordOperation, count)
	for i := range ops {
		ops[i] = recordPut("archive", fmt.Sprintf("sample-%05d", i), 0,
			[]byte(fmt.Sprintf("%08d", i)), payload)
	}
	plan := planRecords(t, nil, ops...)
	if plan.OpCount != count || plan.TotalBytes < 24<<20 || plan.TotalBytes > 64<<20 {
		t.Fatalf("plan op=%d bytes=%d parts=%d", plan.OpCount, plan.TotalBytes, plan.PartCount)
	}
	result, err := sendRecordParts(ctx, d, fixture.scope, plan)
	if err != nil {
		t.Fatal(err)
	}
	if result.Heads[0].HighSeq != count || result.Heads[0].Changed != count {
		t.Fatalf("large commit head: %+v", result.Heads[0])
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Rows != count || usage.UsedBytes < 24<<20 || usage.StagingBatches != 0 {
		t.Fatalf("large commit usage: %+v %v", usage, err)
	}
	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "archive", Keys: []extension.RecordLogicalKey{"sample-04999"},
	})
	if err != nil || !get.Results[0].Found || len(get.Results[0].Record.Data) != 5034 {
		t.Fatalf("large commit point read: %+v %v", get, err)
	}
}

func TestExtensionRecordsLargestValueAndResponsePrefix(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-response-bytes")
	ctx := t.Context()
	ops := make([]extension.RecordOperation, 3)
	for i := range ops {
		ops[i] = recordPut("big", fmt.Sprintf("k%d", i), 0, []byte{byte(i)}, bytes.Repeat([]byte{'v'}, 90<<10))
	}
	mustCommitRecords(t, d, fixture, nil, ops...)
	keys := []extension.RecordLogicalKey{"k0", "k1", "k2"}
	first, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{Collection: "big", Keys: keys})
	if err != nil || first.Consumed < 1 || first.Consumed >= len(keys) || len(first.Results) != first.Consumed {
		t.Fatalf("byte-bounded get: consumed=%d results=%d err=%v", first.Consumed, len(first.Results), err)
	}
	rest, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "big", Keys: keys[first.Consumed:],
	})
	if err != nil || rest.Consumed != len(keys)-first.Consumed {
		t.Fatalf("continued get: %+v %v", rest, err)
	}

	maxValue := bytes.Repeat([]byte{'m'}, extension.RecordValueBytes)
	mustCommitRecords(t, d, fixture, nil, recordPut("limit", "exact", 0, make([]byte, 0), maxValue))
	tooLarge := planRecordsExpectError(t, nil,
		recordPut("limit", "too-large", 0, []byte{1}, append(maxValue, 1)))
	if !errors.Is(tooLarge, extension.ErrStorageQuota) {
		t.Fatalf("oversized value error=%v", tooLarge)
	}
}

func planRecordsExpectError(t *testing.T, guards []extension.RecordGuard, ops ...extension.RecordOperation) error {
	t.Helper()
	_, err := storage.PlanRecordBatch(storage.NewRequestID(time.Now()), guards, ops)
	return err
}

func TestExtensionRecordsStagingGCAndBatchAdmission(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-staging-gc")
	ctx := t.Context()
	plan := multiPartRecordPlan(t, "staged", 129)
	first, _ := plan.Part(0)
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, first); err != nil {
		t.Fatal(err)
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.StagingBatches != 1 || usage.StagingBytes != plan.TotalBytes {
		t.Fatalf("staging reservation: %+v %v", usage, err)
	}
	for i := 0; i < 3; i++ {
		if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, first); err != nil {
			t.Fatal(err)
		}
	}
	var parts int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_record_parts WHERE space_id=$1`, fixture.spaceID).Scan(&parts); err != nil || parts != 1 {
		t.Fatalf("retries multiplied parts=%d err=%v", parts, err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE extension_record_batches SET expires_at=now()-interval '1 second'
		WHERE space_id=$1 AND request_id=$2`, fixture.spaceID, plan.RequestID); err != nil {
		t.Fatal(err)
	}
	finalReq, _ := plan.Part(1)
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, finalReq); !errors.Is(err, extension.ErrRecordExpired) {
		t.Fatalf("expired batch final: %v", err)
	}
	removed, err := d.GCExpiredExtensionRecordBatches(ctx, 10)
	if err != nil || removed < 1 {
		t.Fatalf("expired GC removed=%d err=%v", removed, err)
	}
	usage, err = d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.StagingBatches != 0 {
		t.Fatalf("staging not reclaimed: %+v %v", usage, err)
	}

	for i := 0; i < 2; i++ {
		batch := multiPartRecordPlan(t, fmt.Sprintf("quota%d", i), 129)
		req, _ := batch.Part(0)
		if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, req); err != nil {
			t.Fatalf("admit batch %d: %v", i, err)
		}
	}
	third := multiPartRecordPlan(t, "quota3", 129)
	thirdReq, _ := third.Part(0)
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, thirdReq); !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("third concurrent staging batch: %v", err)
	}
}

func multiPartRecordPlan(t *testing.T, collection string, count int) *storage.PlannedRecordBatch {
	t.Helper()
	ops := make([]extension.RecordOperation, count)
	for i := range ops {
		ops[i] = recordPut(collection, fmt.Sprintf("k%04d", i), 0, []byte{byte(i)}, []byte("staged"))
	}
	plan := planRecords(t, nil, ops...)
	if plan.PartCount < 2 {
		t.Fatalf("test plan has %d parts", plan.PartCount)
	}
	return plan
}

func TestExtensionRecordsCommittedSpaceQuotaRollsBack(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-space-quota")
	ctx := t.Context()
	mustCommitRecords(t, d, fixture, nil, recordPut("entries", "small", 0, []byte{1}, []byte("v")))
	if _, err := d.pool.Exec(ctx, `UPDATE extension_record_heads SET used_bytes=$2 WHERE space_id=$1 AND collection='entries'`,
		fixture.spaceID, extension.RecordSpaceBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := sendRecordParts(ctx, d, fixture.scope, planRecords(t, nil,
		recordPut("entries", "over", 0, []byte{2}, []byte("v")))); !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("space quota error=%v", err)
	}
	get, err := d.ExtensionRecordsGet(ctx, fixture.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"small", "over"},
	})
	if err != nil || get.Results[1].Found || get.HighSeq != 1 {
		t.Fatalf("quota failure partially committed: %+v %v", get, err)
	}
}

func TestExtensionRecordsManagerStagingAndCommittedQuotas(t *testing.T) {
	d := open(t)
	fixture := newRecordFixtureSpace(t, d, "fixture-records-manager-quota")
	ctx := t.Context()
	synthetic := make([]string, 8)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, id := range synthetic {
			_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM extension_record_batches WHERE space_id=$1`, id)
			_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM extension_record_heads WHERE space_id=$1`, id)
			_, _ = d.pool.Exec(cleanupCtx, `DELETE FROM extension_storage_spaces WHERE id=$1`, id)
		}
	})
	now := time.Now().UTC()
	digest := make([]byte, 32)
	for i := range synthetic {
		id := fmt.Sprintf("fixture-manager-quota-space-%02d", i)
		synthetic[i] = id
		if _, err := d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,extension_key,state) VALUES($1,'manager-quota','{}'::jsonb)`, id); err != nil {
			t.Fatal(err)
		}
		if i < 8 {
			if _, err := d.pool.Exec(ctx, `INSERT INTO extension_record_batches(
				space_id,installed_at,request_id,runtime,updated_at,grant_digest,fingerprint,
				part_count,op_count,total_bytes,next_part,part_hashes,expires_at,state)
				VALUES($1,$2,$3,'runtime',$2,$4,$4,1,1,$5,0,'',$6,'staging')`,
				id, now, fmt.Sprintf("manager-batch-%d", i), digest, extension.RecordBatchBytes, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
	}
	plan := multiPartRecordPlan(t, "manager-staging", 129)
	req, _ := plan.Part(0)
	req.TotalBytes = extension.RecordBatchBytes
	if _, err := d.ExtensionRecordsCommitPart(ctx, fixture.scope, req); !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("manager staging quota error=%v", err)
	}

	for _, id := range synthetic {
		if _, err := d.pool.Exec(ctx, `INSERT INTO extension_record_heads(space_id,collection,used_bytes)
			VALUES($1,'bulk',$2)`, id, extension.RecordSpaceBytes); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sendRecordParts(ctx, d, fixture.scope, planRecords(t, nil,
		recordPut("manager", "over", 0, []byte{1}, []byte("v")))); !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("manager committed quota error=%v", err)
	}
}

func TestExtensionRecordsLifecycleRestrictionAndExplicitClear(t *testing.T) {
	d := open(t)
	const id = "fixture-records-lifecycle"
	fixture := newRecordFixtureSpace(t, d, id)
	ctx := t.Context()
	mustCommitRecords(t, d, fixture, nil, recordPut("entries", "kept", 0, []byte{1}, []byte("persisted")))

	_, err := d.pool.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE id=$1`, fixture.spaceID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("old delete path was not restricted: %v", err)
	}
	tx, err := d.beginStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	present, err := extensionRecordsPresentTx(ctx, tx, fixture.spaceID, d.recordNow())
	if err != nil || !present {
		t.Fatalf("present helper=%v err=%v", present, err)
	}
	_ = tx.Rollback(ctx)

	if err := d.DeleteExtensionRecordRetainingData(ctx, fixture.row, true); err != nil {
		t.Fatalf("retain uninstall: %v", err)
	}
	reinstalled := newRecordFixtureSpace(t, d, id)
	get, err := d.ExtensionRecordsGet(ctx, reinstalled.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"kept"},
	})
	if err != nil || get.Results[0].Found || get.HighSeq != 0 {
		t.Fatalf("reinstall inherited records: %+v %v", get, err)
	}
	if _, err := d.ExtensionStorage(ctx, reinstalled.scope, fixtureInitial(), fixtureStorageUpdate("")); err != nil {
		t.Fatal(err)
	}
	mustCommitRecords(t, d, reinstalled, nil, recordPut("entries", "target", 0, []byte{2}, []byte("target-data")))
	owner := reinstalled.scope
	owner.Owner = true
	err = d.RestoreExtensionStorage(ctx, owner, fixture.spaceID, "restore-request", "restore-fingerprint",
		fixtureInitial(), fixtureStorageUpdate("read"))
	if err == nil {
		t.Fatal("restore over a target with record heads succeeded")
	}
	get, err = d.ExtensionRecordsGet(ctx, reinstalled.scope, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"kept", "target"},
	})
	if err != nil || get.Results[0].Found || !get.Results[1].Found {
		t.Fatalf("failed restore changed target: %+v %v", get, err)
	}

	tx, err = d.beginStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := clearExtensionRecordsTx(ctx, tx, reinstalled.spaceID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreExtensionStorage(ctx, owner, fixture.spaceID, "restore-request", "restore-fingerprint",
		fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatalf("restore after explicit clear: %v", err)
	}
	bind := reinstalled.scope
	bind.Start = true
	if _, err := d.ExtensionStorage(ctx, bind, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	bind.Start = false
	get, err = d.ExtensionRecordsGet(ctx, bind, extension.RecordGetQuery{
		Collection: "entries", Keys: []extension.RecordLogicalKey{"kept"},
	})
	if err != nil || !get.Results[0].Found || string(get.Results[0].Record.Data) != "persisted" {
		t.Fatalf("restored records: %+v %v", get, err)
	}
	usage, err := d.ExtensionRecordUsage(ctx, fixture.spaceID)
	if err != nil || usage.Rows != 1 {
		t.Fatalf("restored usage: %+v %v", usage, err)
	}
}
