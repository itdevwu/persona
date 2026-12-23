package intake

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

// LegacyDomain is the root migration registry name for Intake.
const LegacyDomain = "intake"

// legacyDefaultsKey is a private state marker, never an explicit items save.
// It lets a migrated owner keep the old computed default (water/protein after
// any signs of use, activity/trends otherwise) without writing `items`.
const legacyDefaultsKey = "legacy_defaults"

// LegacyEntry is one frozen health_intake row. Amount is the exact numeric(7,1)
// text (a JSON number is also accepted); the Manager must not pre-convert it
// through float64. Seq is the original table sequence and is preserved by the
// host's ordered-import seam, not reallocated by this codec.
type LegacyEntry struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Amount    json.RawMessage `json:"amount"`
	At        time.Time       `json:"at"`
	Note      string          `json:"note"`
	Seq       int64           `json:"seq"`
	CreatedAt time.Time       `json:"created_at"`
	DeletedAt *time.Time      `json:"deleted_at,omitempty"`
}

// LegacyItems is health.items when that setting exists.
type LegacyItems struct {
	Items    []ItemID `json:"items"`
	Revision int64    `json:"revision"`
}

// LegacyInput is the complete frozen Intake source slice. Absent settings are
// different from present-but-empty objects: only a found health.items row is
// written as an explicit Items record.
type LegacyInput struct {
	Entries     []LegacyEntry       `json:"entries"`
	Settings    *LegacySettings     `json:"settings,omitempty"`
	Items       *LegacyItems        `json:"items,omitempty"`
	Reminder    *LegacyReminder     `json:"reminder,omitempty"`
	WaterImport *LegacyWaterReceipt `json:"water_import,omitempty"`
	// WaterPending reports an old extension state with data waiting to be
	// imported. It affects only the computed default item list.
	WaterPending bool `json:"water_pending,omitempty"`
}

// LegacySettings is the manager's health.intake JSON. Pointer fields preserve
// whether a newer/older setting omitted a value, in which case the current
// default fills it exactly as the old reader did.
type LegacySettings struct {
	Water struct {
		Goal         *int   `json:"goal_ml"`
		Cup          *int   `json:"cup_ml"`
		Remind       *bool  `json:"remind"`
		Start        string `json:"start"`
		End          string `json:"end"`
		Interval     *int   `json:"interval_minutes"`
		Weekends     *bool  `json:"weekends"`
		StopWhenDone *bool  `json:"stop_when_done"`
	} `json:"water"`
	Protein struct {
		Goal *int `json:"goal_g"`
	} `json:"protein"`
}

// LegacyReminder is health.intake.water_reminder.
type LegacyReminder struct {
	Last   time.Time      `json:"last"`
	Snooze time.Time      `json:"snooze"`
	Reason ReminderReason `json:"reason"`
}

// LegacyWaterReceipt is health.intake.water_import.
type LegacyWaterReceipt struct {
	At      time.Time `json:"at"`
	Records int       `json:"records"`
	Version string    `json:"version"`
}

// legacyDefaultsDTO is the private unsaved-default marker.
type legacyDefaultsDTO struct {
	Items []ItemID `json:"items"`
}

// ComputeDefaultItems reproduces the old module's healthItemsLocked rule: an
// owner with an intake setting, any entry or tombstone, or pending water
// import sees water and protein first; everyone else starts with activity and
// trends. This is a computed default and is never written as health.items.
func ComputeDefaultItems(hasIntakeSetting, hasEntries, waterPending bool) []ItemID {
	items := make([]ItemID, 0, 4)
	if hasIntakeSetting || hasEntries || waterPending {
		items = append(items, ItemWater, ItemProtein)
	}
	return append(items, ItemActivity, ItemTrends)
}

// ConvertLegacy encodes frozen Intake rows and settings into canonical records.
// It performs no I/O, clock reads or identity selection and is deterministic
// for identical input bytes after JSON decoding.
func ConvertLegacy(raw json.RawMessage) (legacyio.DomainResult, error) {
	var in LegacyInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return legacyio.DomainResult{}, fmt.Errorf("%w: intake input: %v", legacyio.ErrInvalidSource, err)
	}
	ops := make([]legacyio.Op, 0, len(in.Entries)+4)
	for i := range in.Entries {
		op, err := convertLegacyEntry(in.Entries[i])
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.Settings != nil {
		settings := DefaultSettings()
		old := in.Settings
		if old.Water.Goal != nil {
			settings.Water.Goal = *old.Water.Goal
		}
		if old.Water.Cup != nil {
			settings.Water.Cup = *old.Water.Cup
		}
		if old.Water.Remind != nil {
			settings.Water.Remind = *old.Water.Remind
		}
		if old.Water.Start != "" {
			settings.Water.Start = old.Water.Start
		}
		if old.Water.End != "" {
			settings.Water.End = old.Water.End
		}
		if old.Water.Interval != nil {
			settings.Water.Interval = *old.Water.Interval
		}
		if old.Water.Weekends != nil {
			settings.Water.Weekends = *old.Water.Weekends
		}
		if old.Water.StopWhenDone != nil {
			settings.Water.StopWhenDone = *old.Water.StopWhenDone
		}
		if old.Protein.Goal != nil {
			settings.Protein.Goal = *old.Protein.Goal
		}
		if err := settings.Validate(); err != nil {
			return legacyio.DomainResult{}, fmt.Errorf("%w: health.intake: %v", legacyio.ErrInvalidSource, err)
		}
		op, err := legacyio.Put(LegacyDomain, recordCollectionState, recordStateSettings,
			[]byte(recordStateSettings), settings, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.Items != nil {
		state, err := ParseStoredItems(in.Items.Items, in.Items.Revision)
		if err != nil {
			return legacyio.DomainResult{}, fmt.Errorf("%w: health.items: %v", legacyio.ErrInvalidSource, err)
		}
		op, err := legacyio.Put(LegacyDomain, recordCollectionState, recordStateItems,
			[]byte(recordStateItems), state, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.Reminder != nil {
		old := in.Reminder
		dto := recordReminderDTO{Last: utcTime(old.Last), Snooze: utcTime(old.Snooze), Reason: old.Reason}
		op, err := legacyio.Put(LegacyDomain, recordCollectionState, recordStateReminder,
			[]byte(recordStateReminder), dto, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.WaterImport != nil {
		old := in.WaterImport
		if old.At.IsZero() || old.Records < 0 {
			return legacyio.DomainResult{}, fmt.Errorf("%w: invalid water import receipt", legacyio.ErrInvalidSource)
		}
		receipt := ImportReceipt{At: old.At.UTC(), Records: old.Records, Version: old.Version}
		op, err := legacyio.Put(LegacyDomain, recordCollectionState, recordStateReceipt,
			[]byte(recordStateReceipt), receipt, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}

	defaults := ComputeDefaultItems(in.Settings != nil, len(in.Entries) > 0, in.WaterPending)
	marker, err := legacyio.Put(LegacyDomain, recordCollectionState, legacyDefaultsKey,
		[]byte(legacyDefaultsKey), legacyDefaultsDTO{Items: defaults}, 0)
	if err != nil {
		return legacyio.DomainResult{}, err
	}
	ops = append(ops, marker)
	return legacyio.Finalize(LegacyDomain, ops, nil)
}

func convertLegacyEntry(row LegacyEntry) (legacyio.Op, error) {
	if row.ID == "" || len(row.ID) > 192 || row.At.IsZero() || row.CreatedAt.IsZero() || row.Seq < 0 {
		return legacyio.Op{}, fmt.Errorf("%w: intake entry %q missing id/time or negative seq", legacyio.ErrInvalidSource, row.ID)
	}
	if row.Kind != string(KindWater) && row.Kind != string(KindProtein) {
		return legacyio.Op{}, fmt.Errorf("%w: intake entry %q kind %q", legacyio.ErrInvalidSource, row.ID, row.Kind)
	}
	tenths, err := legacyio.ScaledDecimal(row.Amount, 10)
	if err != nil {
		return legacyio.Op{}, fmt.Errorf("%w: intake entry %q amount: %v", legacyio.ErrInvalidSource, row.ID, err)
	}
	dto := recordEntryDTO{
		ID: EntryID(row.ID), Kind: Kind(row.Kind), AmountTenths: tenths,
		At: row.At.UTC(), Note: row.Note, CreatedAt: row.CreatedAt.UTC(),
	}
	if row.DeletedAt != nil {
		deleted := row.DeletedAt.UTC()
		dto.DeletedAt = &deleted
	}
	return legacyio.Put(LegacyDomain, recordCollectionEntries, row.ID,
		entryTimeKey(dto.At, dto.ID), dto, row.Seq)
}

func utcTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}
