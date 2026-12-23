package intake

import (
	"bytes"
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
	in, hasSettings, err := decodeLegacyInput(raw)
	if err != nil {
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
	if hasSettings {
		settings := DefaultSettings()
		if in.Settings != nil {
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
		}
		if settings.Validate() != nil {
			// Match the old reader: one damaged health.intake value is ignored
			// in favor of defaults, without blocking entries or other state.
			settings = DefaultSettings()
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

	defaults := ComputeDefaultItems(hasSettings, len(in.Entries) > 0, in.WaterPending)
	marker, err := legacyio.Put(LegacyDomain, recordCollectionState, legacyDefaultsKey,
		[]byte(legacyDefaultsKey), legacyDefaultsDTO{Items: defaults}, 0)
	if err != nil {
		return legacyio.DomainResult{}, err
	}
	ops = append(ops, marker)
	return legacyio.Finalize(LegacyDomain, ops, nil)
}

// decodeLegacyInput keeps one damaged health.intake value from rejecting the
// frozen envelope. Other fields and entries still use strict decoding. The
// returned hasSettings reports a present, non-null legacy setting even when
// its contents are unusable, preserving the old "owner has Intake state"
// default-item rule.
func decodeLegacyInput(raw []byte) (LegacyInput, bool, error) {
	var in LegacyInput
	settingsRaw, present, err := decodeLegacyEnvelope(raw, &in)
	if err != nil {
		cleaned, ok := recoverInvalidLegacySettings(raw)
		if !ok {
			return LegacyInput{}, false, err
		}
		in = LegacyInput{}
		if _, _, retryErr := decodeLegacyEnvelope(cleaned, &in); retryErr != nil {
			// The envelope has another malformed field; preserve the original
			// invalid-source failure rather than partially migrating it.
			return LegacyInput{}, false, err
		}
		return in, true, nil
	}
	if !present || bytes.Equal(bytes.TrimSpace(settingsRaw), []byte("null")) {
		return in, false, nil
	}
	settings, err := parseLegacyIntakeSettings(settingsRaw)
	if err != nil {
		return in, true, nil
	}
	in.Settings = &settings
	return in, true, nil
}

func decodeLegacyEnvelope(raw []byte, in *LegacyInput) (json.RawMessage, bool, error) {
	type plainLegacyInput LegacyInput
	var envelope struct {
		*plainLegacyInput
		Settings json.RawMessage `json:"settings"`
	}
	envelope.plainLegacyInput = (*plainLegacyInput)(in)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, false, err
	}
	return envelope.Settings, envelope.Settings != nil, nil
}

func parseLegacyIntakeSettings(raw json.RawMessage) (LegacySettings, error) {
	var settings LegacySettings
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		// Some historical setting rows stored the JSON document as a string.
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return LegacySettings{}, err
		}
		trimmed = []byte(encoded)
	}
	if err := json.Unmarshal(trimmed, &settings); err != nil {
		return LegacySettings{}, err
	}
	return settings, nil
}

// recoverInvalidLegacySettings replaces only the top-level settings value
// with null. It is used only after strict envelope decoding failed; if the
// remainder cannot be decoded, the original error is returned.
func recoverInvalidLegacySettings(raw []byte) ([]byte, bool) {
	start, ok := topLevelLegacyValueStart(raw, "settings")
	if !ok {
		return nil, false
	}
	end, ok := legacySettingsValueEnd(raw, start)
	if !ok || end <= start {
		return nil, false
	}
	cleaned := make([]byte, 0, len(raw)+4)
	cleaned = append(cleaned, raw[:start]...)
	cleaned = append(cleaned, "null"...)
	cleaned = append(cleaned, raw[end:]...)
	return cleaned, true
}

func topLevelLegacyValueStart(raw []byte, wantKey string) (int, bool) {
	i := skipLegacyJSONSpace(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return 0, false
	}
	i = skipLegacyJSONSpace(raw, i+1)
	for i < len(raw) {
		if raw[i] == '}' {
			return 0, false
		}
		keyEnd, ok := scanLegacyJSONString(raw, i)
		if !ok {
			return 0, false
		}
		var key string
		if err := json.Unmarshal(raw[i:keyEnd], &key); err != nil {
			return 0, false
		}
		i = skipLegacyJSONSpace(raw, keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return 0, false
		}
		i = skipLegacyJSONSpace(raw, i+1)
		if key == wantKey {
			return i, true
		}
		next, ok := skipLegacyJSONValue(raw, i)
		if !ok {
			return 0, false
		}
		i = skipLegacyJSONSpace(raw, next)
		if i < len(raw) && raw[i] == ',' {
			i = skipLegacyJSONSpace(raw, i+1)
			continue
		}
		return 0, false
	}
	return 0, false
}

func legacySettingsValueEnd(raw []byte, start int) (int, bool) {
	// Prefer the next known top-level member. This also recovers an
	// unbalanced settings object, where naive bracket counting would swallow
	// the rest of the envelope. Nested settings keys never use these names.
	for i := start; i < len(raw); i++ {
		if raw[i] == '"' {
			if end, ok := scanLegacyJSONString(raw, i); ok {
				i = end - 1
				continue
			}
		}
		if raw[i] == ',' && legacyEnvelopeKeyAhead(raw, i+1) {
			return i, true
		}
	}
	if end := trailingLegacyEnvelopeClose(raw); end > start {
		// Settings is the last known member. Replace through everything up
		// to the envelope's own closing brace; naive bracket counting cannot
		// tell an unbalanced settings object from the outer object.
		return end, true
	}
	if end, ok := skipLegacyJSONValue(raw, start); ok && end > start {
		return end, true
	}
	return 0, false
}

func trailingLegacyEnvelopeClose(raw []byte) int {
	end := len(raw) - 1
	for end >= 0 {
		switch raw[end] {
		case ' ', '\t', '\r', '\n':
			end--
		default:
			if raw[end] == '}' {
				return end
			}
			return -1
		}
	}
	return -1
}

func legacyEnvelopeKeyAhead(raw []byte, pos int) bool {
	i := skipLegacyJSONSpace(raw, pos)
	end, ok := scanLegacyJSONString(raw, i)
	if !ok {
		return false
	}
	var key string
	if err := json.Unmarshal(raw[i:end], &key); err != nil {
		return false
	}
	i = skipLegacyJSONSpace(raw, end)
	if i >= len(raw) || raw[i] != ':' {
		return false
	}
	switch key {
	case "entries", "items", "reminder", "water_import", "water_pending":
		return true
	default:
		return false
	}
}

func skipLegacyJSONValue(raw []byte, start int) (int, bool) {
	i := skipLegacyJSONSpace(raw, start)
	if i >= len(raw) {
		return 0, false
	}
	switch raw[i] {
	case '"':
		return scanLegacyJSONString(raw, i)
	case '{', '[':
		depth := 0
		for i < len(raw) {
			if raw[i] == '"' {
				end, ok := scanLegacyJSONString(raw, i)
				if !ok {
					return 0, false
				}
				i = end
				continue
			}
			switch raw[i] {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return 0, false
	default:
		for i < len(raw) {
			switch raw[i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return i, true
			}
			i++
		}
		return i, true
	}
}

func scanLegacyJSONString(raw []byte, start int) (int, bool) {
	if start >= len(raw) || raw[start] != '"' {
		return 0, false
	}
	escaped := false
	for i := start + 1; i < len(raw); i++ {
		if escaped {
			escaped = false
			continue
		}
		switch raw[i] {
		case '\\':
			escaped = true
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

func skipLegacyJSONSpace(raw []byte, i int) int {
	for i < len(raw) {
		switch raw[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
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
