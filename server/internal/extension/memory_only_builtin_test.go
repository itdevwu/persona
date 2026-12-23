package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

type firstWriteStore struct {
	*memStore
	occupy      Record
	putErr      error
	putRecords  []Record
	secretsRead int
}

func (s *firstWriteStore) PutExtension(ctx context.Context, r Record) error {
	return s.PutExtensionPlan(ctx, []Record{r})
}

func (s *firstWriteStore) PutExtensionPlan(ctx context.Context, records []Record) error {
	s.putRecords = append(s.putRecords, slices.Clone(records)...)
	if s.putErr != nil {
		return s.putErr
	}
	if s.occupy.ID != "" {
		for _, row := range records {
			if row.MemoryOnlyBuiltin() {
				if err := s.memStore.PutExtensionPlan(ctx, []Record{s.occupy}); err != nil {
					return err
				}
				return ErrSettingsMoved
			}
		}
	}
	return s.memStore.PutExtensionPlan(ctx, records)
}

func (s *firstWriteStore) ExtensionSecrets(ctx context.Context, id string) (map[string]string, error) {
	s.secretsRead++
	return s.memStore.ExtensionSecrets(ctx, id)
}

func firstWriteRegistry(t *testing.T, store Store) *Registry {
	t.Helper()
	reg := NewRegistry(t.TempDir(), store, rot13{}, 0)
	manifest := &Manifest{ID: "first-write", Version: "1.0.0", Runtime: &Runtime{Command: Command{Path: "personad"}, Args: []string{"sample"}},
		Secrets: []SecretSpec{{Name: "token", Title: "Token"}}}
	if err := reg.AddStandardBuiltin(manifest, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestMemoryOnlyFirstSwitchInsertsOnce(t *testing.T) {
	store := &firstWriteStore{memStore: newMemStore()}
	reg := firstWriteRegistry(t, store)
	p := reg.SnapshotExact("first-write")
	if !p.Record.MemoryOnlyBuiltin() || p.Record.InstalledAt.IsZero() || p.Record.UpdatedAt.IsZero() {
		t.Fatalf("not a generationed memory-only slot: %+v", p.Record)
	}
	generation := p.Record.InstalledAt

	if err := reg.SetEnabled(t.Context(), "first-write", false, "owner"); err != nil {
		t.Fatal(err)
	}
	written := store.rows["first-write"]
	if !written.NewInstallation || written.ExpectedID != "" || written.ExpectedVersion != "" || written.ExpectedConfig != nil {
		t.Fatalf("first switch carried update guards: %+v", written)
	}
	if !written.InstalledAt.Equal(generation) || !written.UpdatedAt.After(generation) || written.Enabled {
		t.Fatalf("first switch changed the generation or revision: %+v", written)
	}
	if reg.SnapshotExact("first-write").Record.MemoryOnlyBuiltin() {
		t.Fatal("committed first write kept the memory-only marker")
	}
	// A later ordinary write is an update with its baseline, not another insert.
	if err := reg.SetEnabled(t.Context(), "first-write", true, "owner"); err != nil {
		t.Fatal(err)
	}
	last := store.putRecords[len(store.putRecords)-1]
	if last.NewInstallation || last.MemoryOnlyBuiltin() || last.ExpectedConfig != nil {
		t.Fatalf("second switch was another first insert: %+v", last)
	}
}

func TestMemoryOnlyFirstWriteFailurePublishesNothing(t *testing.T) {
	store := &firstWriteStore{memStore: newMemStore(), putErr: errors.New("write failed")}
	reg := firstWriteRegistry(t, store)
	before := reg.SnapshotExact("first-write").Record
	if err := reg.SetEnabled(t.Context(), "first-write", false, "owner"); err == nil {
		t.Fatal("failed write succeeded")
	}
	after := reg.SnapshotExact("first-write").Record
	if !after.Enabled || !after.MemoryOnlyBuiltin() || !after.UpdatedAt.Equal(before.UpdatedAt) || len(store.rows) != 0 {
		t.Fatalf("failed write published state: before %+v after %+v rows %d", before, after, len(store.rows))
	}
}

func TestMemoryOnlyFirstWriteLosesNameRace(t *testing.T) {
	occupy := Record{ID: "first-write", Source: SourceInstalled, Version: "9.0.0", Enabled: true, InstalledAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	store := &firstWriteStore{memStore: newMemStore(), occupy: occupy}
	reg := firstWriteRegistry(t, store)
	if err := reg.SetEnabled(t.Context(), "first-write", false, "owner"); !errors.Is(err, ErrSettingsMoved) {
		t.Fatalf("race error = %v", err)
	}
	if p := reg.SnapshotExact("first-write"); !p.Record.Enabled || !p.Record.MemoryOnlyBuiltin() {
		t.Fatalf("lost race published the change: %+v", p.Record)
	}
}

func TestMemoryOnlySecretDoesNotReadOrClearAnotherRow(t *testing.T) {
	store := &firstWriteStore{memStore: newMemStore()}
	store.secrets["first-write"] = map[string]string{"token": "some-other-installation"}
	reg := firstWriteRegistry(t, store)
	if err := reg.SetSecret(t.Context(), "first-write", "token", "owner-value", "owner"); err != nil {
		t.Fatal(err)
	}
	if store.secretsRead != 0 {
		t.Fatalf("first secret read %d rows by an unowned name", store.secretsRead)
	}
	written := store.putRecords[0]
	if len(written.PutSecrets) != 1 || written.ExpectedID != "" || !written.NewInstallation {
		t.Fatalf("secret was not committed with the first insert: %+v", written)
	}
	if got := store.secrets["first-write"]["token"]; got == "some-other-installation" || got == "" {
		t.Fatalf("sealed secret not replaced by the same transaction: %q", got)
	}
	if reg.SnapshotExact("first-write").Record.MemoryOnlyBuiltin() {
		t.Fatal("secret commit kept memory-only marker")
	}
}

func TestMemoryOnlyConfigSkipsUnownedSecretCleanup(t *testing.T) {
	store := &firstWriteStore{memStore: newMemStore()}
	store.secrets["first-write"] = map[string]string{"token": "unowned"}
	reg := firstWriteRegistry(t, store)
	cleared, err := reg.SetConfigClearing(t.Context(), "first-write", json.RawMessage(`{}`), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared) != 0 || store.secretsRead != 0 {
		t.Fatalf("first config read/cleared unowned secrets: cleared %v reads %d", cleared, store.secretsRead)
	}
	if len(store.rows) != 1 || store.rows["first-write"].ExpectedConfig != nil {
		t.Fatalf("config did not insert cleanly: %+v", store.rows)
	}
}
