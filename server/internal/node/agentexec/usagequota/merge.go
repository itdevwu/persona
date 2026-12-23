// The cross-source aggregation state machine: laying a fresh poll over the kept samples and
// projecting the sorted usage.windows snapshot view.

package usagequota

import (
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// DecodeDisabledProviders reports whether the field was present. Null leaves the list nil and [] clears it.
func DecodeDisabledProviders(raw json.RawMessage) ([]string, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var rawItems []*string
	if err := json.Unmarshal(raw, &rawItems); err != nil {
		return nil, true, err
	}
	if rawItems == nil {
		return nil, true, nil
	}
	providers := make([]string, len(rawItems))
	for i, item := range rawItems {
		if item == nil {
			return nil, true, errors.New("usage_windows_disabled_providers entries must be strings")
		}
		providers[i] = *item
	}
	return providers, true, nil
}

// UsageConfigReadyWithoutValues reports whether a full handover or an explicit null provider field
// confirms usage configuration when neither usage setting carries a value.
func UsageConfigReadyWithoutValues(hasUsageWindows, hasDisabledProviders, hasMachineID, providersFieldPresent bool) bool {
	return !hasUsageWindows && !hasDisabledProviders && (hasMachineID || providersFieldPresent)
}

// NormalizeProviderNames returns a sorted set of non-empty provider names.
func NormalizeProviderNames(providers []string) []string {
	out := make([]string, 0, len(providers))
	for _, provider := range providers {
		if provider = strings.ToLower(strings.TrimSpace(provider)); provider != "" {
			out = append(out, provider)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// MergeUsage lays this poll over the kept samples. An old rollout does not displace a newer
// verified Codex snapshot during a failed refresh. A quiet source keeps its last sample for MaxAge.
func MergeUsage(kept, found map[string]proto.UsageNodeAccount, now time.Time) map[string]proto.UsageNodeAccount {
	out := map[string]proto.UsageNodeAccount{}
	for k, a := range kept {
		if now.Sub(a.SampledAt) <= MaxAge {
			out[k] = a
		}
	}
	for k, a := range found {
		previous, hadPrev := out[k]
		if a.ReadingSource == proto.UsageReadingLocalFile && hadPrev && !a.SampledAt.After(previous.SampledAt) {
			continue
		}
		if previous.AccountKey != "" && a.AccountKey == "" && !a.SampledAt.After(previous.SampledAt) {
			continue
		}
		// Only the wrapper's identity cache knows when the account was last confirmed.
		if strings.HasPrefix(k, AgyUsagePrefix) && IsAgyUsageProvider(a.Provider) && IsAgyUsageProvider(previous.Provider) &&
			a.Name == "Antigravity" && a.Plan == "" && a.AccountKey == "" {
			if !a.SampledAt.After(previous.SampledAt) {
				continue
			}
		}
		// Preserve a carried Claude tier on an unnamed status-line drop across repeated refreshes and CLI sample
		// expiry while its active plan window still identifies the same account.
		if IsClaudeStatusKey(k) && hadPrev && previous.Details == nil && a.Details == nil &&
			a.Plan == "" && previous.Plan != "" && SameClaudeNodeAccount(previous, a) {
			a.Plan = previous.Plan
			if a.Name == "" || a.Name == "Claude" {
				a.Name = ClaudeAccountName(previous.Plan)
			}
		}
		if len(a.Launchers) == 0 && len(previous.Launchers) > 0 {
			a.Launchers = previous.Launchers
		}
		out[k] = a
	}
	BoundLocalUsageFiles(out)
	CarryClaudeCLIPlansToStatus(out)
	return out
}

// FormatSnapshot deduplicates and orders the view into the usage.windows payload. It mutates the
// passed map's accounts through the dedupe steps (the node passes a cloned map). now is the
// clock used for freshness decisions so callers can inject a controlled time.
func FormatSnapshot(view map[string]proto.UsageNodeAccount, at, now time.Time) proto.UsageSnapshot {
	DedupeClaudeUsage(view, now)
	DedupeAgyUsage(view)
	keys := make([]string, 0, len(view))
	for k := range view {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := proto.UsageSnapshot{Enabled: true, CollectedAt: at, Accounts: []proto.UsageNodeAccount{}}
	for _, k := range keys {
		a := view[k]
		if a.ReadingSource == proto.UsageReadingLocalFile && len(a.Windows) == 0 && a.Balance == nil {
			continue
		}
		SanitizeClaudeDetailsAccount(&a)
		NormalizeAgyUsageTitle(&a.UsageAccount)
		out.Accounts = append(out.Accounts, a)
	}
	return out
}
