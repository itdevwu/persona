package relayrows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
)

type inFlight struct {
	count  int
	before json.RawMessage
}

// IsUncertainWriteError reports whether a failed persistence write may have committed on the database
// despite returning an error (for example a network disconnect or deadline timeout).
func IsUncertainWriteError(err error) bool {
	if err == nil ||
		errors.Is(err, ErrNotReady) ||
		errors.Is(err, ErrReloaded) ||
		errors.Is(err, ErrConflict) ||
		errors.Is(err, db.ErrWriterLeaseLost) ||
		errors.Is(err, db.ErrSettingRevisionConflict) {
		return false
	}
	if _, rolledBack := errors.AsType[*db.SettingsRollbackError](err); rolledBack {
		return false
	}
	return true
}

// Unlocked writes the rows of convs with mu released over the I/O. The caller
// holds mu, which guards live, persisted, and loaded, and holds it again on return.
// persisted follows what is being written, and KeepInFlight merges the
// (before -> live) delta onto a conflicting reread; a row that was not written
// gets its old persisted entries back.
func (b *Book) Unlocked(ctx context.Context, mu sync.Locker, live, persisted any, loaded *bool, convs ...string) (err error) {
	if !b.Ready() {
		return ErrNotReady
	}
	if loaded != nil && !*loaded {
		return ErrReloaded
	}
	convs = slices.Compact(slices.Sorted(slices.Values(convs)))
	convs = slices.DeleteFunc(convs, func(c string) bool { return c == "" })
	if len(convs) == 0 {
		return nil
	}
	before := reflect.New(reflect.TypeOf(persisted).Elem()).Interface()
	beforeRaw := make(map[string]json.RawMessage, len(convs))
	for _, conv := range convs {
		if err := copyConversation(before, persisted, conv); err != nil {
			return err
		}
		raw, err := section(persisted, conv)
		if err != nil {
			return err
		}
		beforeRaw[conv] = raw
	}
	epoch, version := b.current()
	done := 0
	if b.flying == nil {
		b.flying = map[string]*inFlight{}
	}
	for _, conv := range convs {
		if f := b.flying[conv]; f != nil {
			f.count++
		} else {
			b.flying[conv] = &inFlight{count: 1, before: beforeRaw[conv]}
		}
	}
	mu.Unlock()
	defer func() {
		mu.Lock()
		for _, conv := range convs {
			if f := b.flying[conv]; f != nil {
				if f.count--; f.count == 0 {
					delete(b.flying, conv)
				}
			}
		}
		nowEpoch, nowVersion := b.current()
		switch {
		case err == nil:
		case nowEpoch != epoch || (loaded != nil && !*loaded):
			err = ErrReloaded
		case nowVersion == version: // no whole-state save has replaced persisted since
			for _, conv := range convs[done:] {
				_ = copyConversation(persisted, before, conv)
			}
		}
	}()
	for _, conv := range convs {
		var copyErr error
		err = b.Flush(ctx, conv, func() (json.RawMessage, bool) {
			mu.Lock()
			defer mu.Unlock()
			if b.epochNow() != epoch || (loaded != nil && !*loaded) {
				return nil, false
			}
			raw, serr := section(live, conv)
			if serr == nil {
				serr = copyConversation(persisted, live, conv)
			}
			copyErr = serr
			return raw, serr == nil
		})
		if copyErr != nil {
			return copyErr
		}
		if err != nil {
			return err
		}
		done++
	}
	return nil
}

func (b *Book) epochNow() int64 {
	epoch, _ := b.current()
	return epoch
}

// SyncInFlight refreshes the recorded before-snapshot of any in-flight Unlocked
// writes after a whole-state save commits and replaces persisted. Callers hold
// the lock they gave Unlocked.
func (b *Book) SyncInFlight(persisted any) {
	for conv, f := range b.flying {
		if raw, err := section(persisted, conv); err == nil {
			f.before = raw
		}
	}
	if b.flyingHead != nil {
		if raw, err := headSectionExcluding(persisted, b.excludedHead()); err == nil {
			b.flyingHead.before = raw
		}
	}
}

// KeepInFlight replays only the per-conversation (and optional head) (before -> live)
// deltas currently being written by Unlocked or follow-up flushes onto fresh using merge,
// preserving concurrent database writes to the same scope in fresh. Callers hold the lock
// they gave Unlocked.
func KeepInFlight[S any](b *Book, fresh, live S, merge func(base, target, cur S) S) S {
	if len(b.flying) == 0 && b.flyingHead == nil {
		return fresh
	}
	var base, target S
	for conv, f := range b.flying {
		_ = applySection(&base, conv, f.before)
		CopyConversation(&target, &live, conv)
	}
	if b.flyingHead != nil {
		exclude := b.excludedHead()
		_ = applyHeadSectionExcluding(&base, b.flyingHead.before, exclude)
		copyHeadExcluding(&target, &live, exclude)
	}
	return merge(base, target, fresh)
}

// AdmitUnlocked stages and commits one conversation's mutation directly to the store
// before publishing it into live, releasing mu over the I/O while holding the
// conversation's stripe lock. Caller holds mu on entry and holds mu again on return.
//
// Only the target conversation's entries are cloned and merged; unrelated conversations
// in live and persisted are never copied or encoded.
func AdmitUnlocked[S any](
	ctx context.Context,
	b *Book,
	mu sync.Locker,
	live, persisted *S,
	loaded *bool,
	conv string,
	durable bool,
	_ func(S) S,
	apply func(*S),
	merge func(base, target, cur S) S,
	fallback func(context.Context) error,
	onPostCommitErr func(error),
) error {
	var fb func(context.Context) (bool, error)
	if fallback != nil {
		fb = func(ctx context.Context) (bool, error) {
			err := fallback(ctx)
			return err == nil, err
		}
	}
	_, err := CommitScopedUnlocked(ctx, b, mu, live, persisted, loaded, conv, false, durable,
		func(cand *S) bool { apply(cand); return true },
		merge, fb, onPostCommitErr)
	return err
}

// CommitScopedUnlocked stages and commits a mutation scoped to one conversation (and
// optionally cross-conversation head fields when includeHead is true) directly to the
// store before publishing it into live, releasing mu over the I/O. Caller holds mu on
// entry and holds mu again on return.
//
// Only conv's entries (and head fields when includeHead is true) are cloned, encoded,
// and merged; unrelated conversations are never copied. When apply returns false, the
// operation completes as a clean no-op without writing to the store or mutating live.
// When includeHead is true and apply leaves the cross-conversation head unchanged, only
// conv's row is written; when the head also changes, head and conv are written atomically
// via CompareSettingsRevisions.
func CommitScopedUnlocked[S any](
	ctx context.Context,
	b *Book,
	mu sync.Locker,
	live, persisted *S,
	loaded *bool,
	conv string,
	includeHead bool,
	durable bool,
	apply func(*S) bool,
	merge func(base, target, cur S) S,
	fallback func(context.Context) (bool, error),
	onPostCommitErr func(error),
) (bool, error) {
	runFallback := func() (bool, error) {
		if fallback == nil {
			return false, ErrNotReady
		}
		committed, err := fallback(ctx)
		if err != nil && durable && IsUncertainWriteError(err) {
			*loaded = false
		}
		return committed, err
	}
	if !b.Ready() {
		return runFallback()
	}
	if !*loaded {
		return false, ErrReloaded
	}
	b.mu.Lock()
	epoch := b.epoch
	headKey := b.head
	convKey := headKey + rowInfix + conv
	b.mu.Unlock()

	mu.Unlock()
	var unlockStripes func()
	if includeHead {
		unlockStripes = b.lockForKeys(headKey, convKey)
	} else {
		lock := b.lockFor(convKey)
		lock.Lock()
		unlockStripes = lock.Unlock
	}
	muHeld := false
	lockHeld := true
	defer func() {
		if !muHeld {
			mu.Lock()
		}
		if lockHeld {
			unlockStripes()
		}
	}()

	for range attempts {
		mu.Lock()
		muHeld = true
		if !*loaded || b.epochNow() != epoch {
			return false, ErrReloaded
		}
		exclude := b.excludedHead()
		stageBase := cloneScoped(live, conv, includeHead, exclude)
		cand := cloneScoped(&stageBase, conv, includeHead, exclude)
		if !apply(&cand) {
			return false, nil
		}
		candConvRaw, serr := section(&cand, conv)
		if serr != nil {
			return false, serr
		}
		candConvVal := canonical(candConvRaw)
		var candHeadVal []byte
		headChanged := false
		if includeHead {
			stageHeadVal, herr := headSectionExcluding(&stageBase, exclude)
			if herr != nil {
				return false, herr
			}
			candHeadVal, herr = headSectionExcluding(&cand, exclude)
			if herr != nil {
				return false, herr
			}
			headChanged = !bytes.Equal(stageHeadVal, candHeadVal)
		}
		b.mu.Lock()
		s := b.store
		oldConv := b.rows[convKey]
		oldHead := b.rows[headKey]
		ready := s != nil && b.split && b.migrated
		ioEpoch, ioInvGen := b.epoch, b.invalidateGen
		b.mu.Unlock()
		if !ready {
			unlockStripes()
			lockHeld = false
			return runFallback()
		}
		if ioEpoch != epoch {
			return false, ErrReloaded
		}
		mu.Unlock()
		muHeld = false

		var nextConvRev, nextHeadRev int64
		var saved bool
		var err error
		if !headChanged {
			nextConvRev, saved, err = s.CompareSettingRevision(ctx, convKey, oldConv.rev, json.RawMessage(candConvVal))
		} else {
			var revs map[string]int64
			revs, saved, err = s.CompareSettingsRevisions(ctx,
				map[string]int64{headKey: oldHead.rev, convKey: oldConv.rev},
				map[string]any{headKey: json.RawMessage(candHeadVal), convKey: json.RawMessage(candConvVal)})
			if err == nil && saved {
				nextHeadRev, nextConvRev = revs[headKey], revs[convKey]
			}
		}
		if err != nil {
			if durable && IsUncertainWriteError(err) {
				mu.Lock()
				muHeld = true
				*loaded = false
			}
			return false, err
		}
		if !saved {
			var freshConvRev, freshHeadRev int64
			var curConvVal, curHeadVal []byte
			if !headChanged {
				var cur json.RawMessage
				var rerr error
				freshConvRev, _, rerr = s.SettingWithRevision(ctx, convKey, &cur)
				if rerr != nil {
					return false, rerr
				}
				curConvVal = canonical(cur)
			} else {
				curHead, curConv := new(json.RawMessage), new(json.RawMessage)
				revs, rerr := s.SettingsWithRevisions(ctx, map[string]any{headKey: curHead, convKey: curConv})
				if rerr != nil {
					return false, rerr
				}
				freshHeadRev, freshConvRev = revs[headKey], revs[convKey]
				curHeadVal, curConvVal = canonical(*curHead), canonical(*curConv)
			}
			mu.Lock()
			muHeld = true
			legacyExcluded := headChanged && rawHasNonEmptyKeys(curHeadVal, exclude)
			b.mu.Lock()
			nowEpoch, nowInvGen := b.epoch, b.invalidateGen
			prevConvRev := b.rows[convKey].rev
			prevHeadRev := b.rows[headKey].rev
			if nowEpoch == ioEpoch {
				updateConflictRowLocked(b, convKey, oldConv.rev, prevConvRev, freshConvRev, curConvVal, nowInvGen == ioInvGen)
				if headChanged && !legacyExcluded {
					updateConflictRowLocked(b, headKey, oldHead.rev, prevHeadRev, freshHeadRev, curHeadVal, nowInvGen == ioInvGen)
				}
			}
			b.mu.Unlock()
			if nowEpoch != epoch || !*loaded {
				return false, ErrReloaded
			}
			if legacyExcluded {
				unlockStripes()
				lockHeld = false
				return runFallback()
			}
			convAdvanced := freshConvRev > prevConvRev
			headAdvanced := headChanged && freshHeadRev > prevHeadRev
			if convAdvanced || headAdvanced {
				localBase := cloneScoped(persisted, conv, headChanged, exclude)
				localTarget := cloneScoped(live, conv, headChanged, exclude)
				freshBase := cloneScoped(persisted, conv, headChanged, exclude)
				if convAdvanced {
					_ = applySection(&freshBase, conv, curConvVal)
				}
				if headAdvanced {
					_ = applyHeadSectionExcluding(&freshBase, curHeadVal, exclude)
				}
				merged := merge(localBase, localTarget, freshBase)
				if convAdvanced {
					CopyConversation(live, &merged, conv)
					_ = applySection(persisted, conv, curConvVal)
				}
				if headAdvanced {
					copyHeadExcluding(live, &merged, exclude)
					_ = applyHeadSectionExcluding(persisted, curHeadVal, exclude)
				}
			}
			mu.Unlock()
			muHeld = false
			continue
		}

		mu.Lock()
		muHeld = true
		b.mu.Lock()
		nowEpoch, nowInvGen := b.epoch, b.invalidateGen
		existingConv := b.rows[convKey]
		existingHead := b.rows[headKey]
		if nowEpoch == ioEpoch && nowInvGen == ioInvGen {
			b.keepFresh(convKey, makeRow(nextConvRev, candConvVal))
			if headChanged {
				b.keepFresh(headKey, makeRow(nextHeadRev, candHeadVal))
			}
		}
		b.mu.Unlock()
		if nowEpoch != epoch || !*loaded {
			if existingConv.rev < nextConvRev || (headChanged && existingHead.rev < nextHeadRev) {
				*loaded = false
			}
			if verifyCommittedScoped(ctx, s, mu, &muHeld, headKey, convKey, conv, headChanged, exclude, nextHeadRev, nextConvRev, candHeadVal, candConvVal, stageBase, cand, merge) {
				return true, nil
			}
			return false, ErrReloaded
		}
		if nowInvGen == ioInvGen && existingConv.rev >= nextConvRev && (!headChanged || existingHead.rev >= nextHeadRev) {
			return true, nil
		}
		var beforeFollowUp S
		if nowInvGen != ioInvGen {
			beforeFollowUp = cloneScoped(persisted, conv, headChanged, exclude)
		}
		mergeBase, mergeCand := stageBase, cand
		if includeHead && !headChanged {
			mergeBase = CloneConversation(&stageBase, conv)
			mergeCand = CloneConversation(&cand, conv)
		}
		liveScope := cloneScoped(live, conv, headChanged, exclude)
		merged := merge(mergeBase, mergeCand, liveScope)
		copyScopedExcluding(live, &merged, conv, headChanged, exclude)
		if nowInvGen == ioInvGen {
			copyScopedExcluding(persisted, &cand, conv, headChanged, exclude)
			return true, nil
		}

		// An out-of-band Invalidate occurred while our commit was in flight: preserve
		// the post-Invalidate persisted baseline while flushing live back to the store.
		beforeConvRaw, berr := section(&beforeFollowUp, conv)
		if berr == nil {
			if b.flying == nil {
				b.flying = map[string]*inFlight{}
			}
			if f := b.flying[conv]; f != nil {
				f.count++
			} else {
				b.flying[conv] = &inFlight{count: 1, before: beforeConvRaw}
			}
		}
		var headTrackErr error
		if headChanged {
			var beforeHeadRaw json.RawMessage
			beforeHeadRaw, headTrackErr = headSectionExcluding(&beforeFollowUp, exclude)
			if headTrackErr == nil {
				if b.flyingHead != nil {
					b.flyingHead.count++
				} else {
					b.flyingHead = &inFlight{count: 1, before: beforeHeadRaw}
				}
			}
		}
		_, verBefore := b.current()
		mu.Unlock()
		muHeld = false

		var ferr error
		if !headChanged {
			ferr = b.flushLocked(ctx, convKey, func() (json.RawMessage, bool) {
				mu.Lock()
				defer mu.Unlock()
				if !*loaded || b.epochNow() != epoch {
					return nil, false
				}
				raw, rerr := section(live, conv)
				if rerr == nil {
					CopyConversation(persisted, live, conv)
				}
				return raw, rerr == nil
			})
		} else {
			ferr = b.flushScopedLocked(ctx, headKey, convKey, func() (json.RawMessage, json.RawMessage, bool) {
				mu.Lock()
				defer mu.Unlock()
				if !*loaded || b.epochNow() != epoch {
					return nil, nil, false
				}
				hRaw, herr := headSectionExcluding(live, exclude)
				cRaw, cerr := section(live, conv)
				if herr == nil && cerr == nil {
					copyScopedExcluding(persisted, live, conv, true, exclude)
				}
				return hRaw, cRaw, herr == nil && cerr == nil
			})
		}

		mu.Lock()
		muHeld = true
		if berr == nil {
			if f := b.flying[conv]; f != nil {
				if f.count--; f.count == 0 {
					delete(b.flying, conv)
				}
			}
		}
		if headChanged && headTrackErr == nil && b.flyingHead != nil {
			if b.flyingHead.count--; b.flyingHead.count == 0 {
				b.flyingHead = nil
			}
		}
		if ferr != nil {
			curEpoch, curVer := b.current()
			if curEpoch == epoch && curVer == verBefore {
				copyScopedExcluding(persisted, &beforeFollowUp, conv, headChanged, exclude)
			}
			retryable := db.IsTransientWriteError(ferr) || errors.Is(ferr, db.ErrWriterLeaseLost)
			if !*loaded || curEpoch != epoch || !retryable {
				if verifyCommittedScoped(ctx, s, mu, &muHeld, headKey, convKey, conv, headChanged, exclude, nextHeadRev, nextConvRev, candHeadVal, candConvVal, stageBase, cand, merge) {
					return true, nil
				}
				if curEpoch == epoch && *loaded {
					*loaded = false
				}
				return false, ErrReloaded
			}
			if onPostCommitErr != nil {
				onPostCommitErr(ferr)
			}
		}
		return true, nil
	}
	return false, ErrConflict
}

func updateConflictRowLocked(b *Book, key string, oldRev, prevRev, freshRev int64, curVal []byte, sameInvGen bool) {
	switch {
	case freshRev == 0:
		if b.rows[key].rev == oldRev {
			delete(b.rows, key)
		}
	case sameInvGen:
		b.keepFresh(key, makeRow(freshRev, curVal))
	case freshRev > prevRev:
		b.rows[key] = row{rev: freshRev}
	}
}

// verifyCommittedScoped rereads convKey (and headKey when headChanged is true) without
// holding mu and verifies under mu that the stored row(s) still contain the committed
// (stageBase -> cand) delta.
func verifyCommittedScoped[S any](
	ctx context.Context,
	s Store,
	mu sync.Locker,
	muHeld *bool,
	headKey, convKey, conv string,
	headChanged bool,
	exclude []string,
	nextHeadRev, nextConvRev int64,
	candHeadVal, candConvVal []byte,
	stageBase, cand S,
	merge func(base, target, cur S) S,
) bool {
	if *muHeld {
		mu.Unlock()
		*muHeld = false
	}
	var freshConvRev, freshHeadRev int64
	var curConvVal, curHeadVal []byte
	var convOK, headOK bool
	if !headChanged {
		var cur json.RawMessage
		var rerr error
		freshConvRev, convOK, rerr = s.SettingWithRevision(ctx, convKey, &cur)
		mu.Lock()
		*muHeld = true
		if rerr != nil {
			return false
		}
		curConvVal = canonical(cur)
		if convOK && freshConvRev == nextConvRev && bytes.Equal(curConvVal, candConvVal) {
			return true
		}
		if !convOK || freshConvRev == 0 {
			return string(candConvVal) == empty
		}
	} else {
		curHead, curConv := new(json.RawMessage), new(json.RawMessage)
		revs, rerr := s.SettingsWithRevisions(ctx, map[string]any{headKey: curHead, convKey: curConv})
		mu.Lock()
		*muHeld = true
		if rerr != nil {
			return false
		}
		freshHeadRev, freshConvRev = revs[headKey], revs[convKey]
		headOK, convOK = freshHeadRev > 0, freshConvRev > 0
		curHeadVal, curConvVal = canonical(*curHead), canonical(*curConv)
		if headOK && freshHeadRev == nextHeadRev && bytes.Equal(curHeadVal, candHeadVal) &&
			convOK && freshConvRev == nextConvRev && bytes.Equal(curConvVal, candConvVal) {
			return true
		}
		if (!convOK && string(candConvVal) != empty) || (!headOK && string(candHeadVal) != empty) {
			return false
		}
	}

	var freshDoc S
	if convOK {
		if err := applySection(&freshDoc, conv, curConvVal); err != nil {
			return false
		}
	}
	if headChanged && headOK {
		if err := applyHeadSectionExcluding(&freshDoc, curHeadVal, exclude); err != nil {
			return false
		}
	}
	convBase := cloneScoped(&stageBase, conv, headChanged, exclude)
	convCand := cloneScoped(&cand, conv, headChanged, exclude)
	freshConvRaw, ferr := section(&freshDoc, conv)
	if ferr != nil {
		return false
	}
	merged := merge(convBase, convCand, freshDoc)
	mergedConvRaw, merr := section(&merged, conv)
	if merr != nil {
		return false
	}
	if !bytes.Equal(canonical(mergedConvRaw), canonical(freshConvRaw)) {
		return false
	}
	if headChanged {
		freshHeadRaw, herr := headSectionExcluding(&freshDoc, exclude)
		if herr != nil {
			return false
		}
		mergedHeadRaw, mherr := headSectionExcluding(&merged, exclude)
		if mherr != nil {
			return false
		}
		if !bytes.Equal(mergedHeadRaw, freshHeadRaw) {
			return false
		}
	}
	return true
}

// CommitOrFallback runs CommitScopedUnlocked when b is Ready and otherwise runs
// wholeFallback directly under mu. usedFallback reports whether wholeFallback ran.
func CommitOrFallback[S any](
	ctx context.Context,
	b *Book,
	mu sync.Locker,
	live, persisted *S,
	loaded *bool,
	conv string,
	includeHead bool,
	durable bool,
	apply func(*S) bool,
	merge func(base, target, cur S) S,
	wholeFallback func(context.Context) (bool, error),
	onPostCommitErr func(error),
) (committed, usedFallback bool, err error) {
	if !b.Ready() {
		committed, err = wholeFallback(ctx)
		return committed, true, err
	}
	committed, err = CommitScopedUnlocked(ctx, b, mu, live, persisted, loaded, conv, includeHead, durable,
		apply, merge,
		func(fctx context.Context) (bool, error) {
			usedFallback = true
			return wholeFallback(fctx)
		}, onPostCommitErr)
	return committed, usedFallback, err
}

// RunAdmit persists an admitted relay via CommitOrFallback and applies the
// best-effort retry policy when durable is false and persistence fails.
// committed is true only when persistence succeeded.
func RunAdmit[S any](
	ctx context.Context,
	b *Book,
	mu sync.Locker,
	live, persisted *S,
	loaded *bool,
	conv string,
	includeHead bool,
	durable bool,
	applyRow func(*S) bool,
	applyWhole func(*S),
	merge func(base, target, cur S) S,
	commitWhole func(context.Context) error,
	onErr func(usedFallback bool, err error),
	onRetry func(error),
) (committed, usedFallback bool, err error) {
	committed, usedFallback, err = CommitOrFallback(ctx, b, mu, live, persisted, loaded, conv, includeHead, durable,
		applyRow, merge,
		func(fctx context.Context) (bool, error) {
			ferr := commitWhole(fctx)
			return ferr == nil, ferr
		}, onRetry)
	if err == nil {
		return committed, usedFallback, nil
	}
	if onErr != nil {
		onErr(usedFallback, err)
	}
	if !durable {
		applyWhole(live)
		if onRetry != nil {
			onRetry(err)
		}
		return false, usedFallback, nil
	}
	return false, usedFallback, err
}

// RetireOrFallback commits a queue-head retirement via CommitScopedUnlocked when b is
// Ready, or via a whole-state save with O(1) scoped rollback otherwise. Any write error
// leaves live unmutated and marks *loaded false so the next read reloads from the store.
func RetireOrFallback[S any](
	ctx context.Context,
	b *Book,
	mu sync.Locker,
	live, persisted *S,
	loaded *bool,
	conv string,
	includeHead bool,
	apply func(*S) bool,
	merge func(base, target, cur S) S,
	onBeforeWhole func(),
	saveWhole func() error,
	onRowErr func(error),
	onPostCommitErr func(error),
) (taken bool, err error) {
	wholeFallback := func(context.Context) (bool, error) {
		if onBeforeWhole != nil {
			onBeforeWhole()
		}
		exclude := b.excludedHead()
		before := cloneScoped(live, conv, includeHead, exclude)
		if !apply(live) {
			return false, nil
		}
		if saveErr := saveWhole(); saveErr != nil {
			copyScopedExcluding(live, &before, conv, includeHead, exclude)
			*loaded = false
			return false, saveErr
		}
		return true, nil
	}
	if !b.Ready() {
		return wholeFallback(ctx)
	}
	taken, err = CommitScopedUnlocked(ctx, b, mu, live, persisted, loaded, conv, includeHead, true,
		apply, merge, wholeFallback, onPostCommitErr)
	if err != nil {
		if onRowErr != nil {
			onRowErr(err)
		}
		*loaded = false
		return false, err
	}
	return taken, nil
}
