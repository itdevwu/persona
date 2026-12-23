package agentexec

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/agentdesc"
)

// RegisterBuiltins adds every built-in descriptor to r's Descriptors table
// under its canonical family/preferred protocol key. Registration is
// assembly-time and fails on a duplicate key, matching the other tables.
func RegisterBuiltins(r *Registry) error {
	if r == nil {
		return fmt.Errorf("agentexec: cannot register descriptors into a nil registry")
	}
	for _, d := range agentdesc.Descriptors() {
		key := AdapterKey{Family: d.Identity.Family, Protocol: d.Identity.Protocol}
		if err := r.Descriptors.Register(key, d); err != nil {
			return err
		}
	}
	return nil
}

// DescriptorByFamily resolves a canonical family id or any of its aliases from
// the registered descriptor table. The match is normalization-based and the
// returned descriptor keeps its canonical Family. A nil table, nil registry or
// unknown family returns the zero descriptor and false.
func DescriptorByFamily(table *Table[DriverDescriptor], family string) (DriverDescriptor, bool) {
	if table == nil {
		return DriverDescriptor{}, false
	}
	// Scan in the table's deterministic key order. Lookup takes the table
	// lock and returns a deep copy, so the dynamic table is safe to read while
	// another connection registers or revokes.
	for _, key := range table.Keys() {
		d, ok := table.Lookup(key)
		if ok && d.MatchesFamily(family) {
			return d, true
		}
	}
	return DriverDescriptor{}, false
}

// DescriptorByFamily resolves a family/alias from the registry's descriptor
// table. A nil registry or unknown family returns false rather than an error.
func (r *Registry) DescriptorByFamily(family string) (DriverDescriptor, bool) {
	if r == nil {
		return DriverDescriptor{}, false
	}
	return DescriptorByFamily(&r.Descriptors, family)
}
