// Package codemode runs bounded JavaScript orchestration scripts inside a fresh in-process goja VM
// against a caller-supplied session tool catalog.
//
// It is a domain-neutral leaf library: it imports only the Go standard library and goja, holds no
// credentials or permissions of its own, and delegates every permitted tool invocation through a
// narrow Caller interface. By default only non-meta tools marked access == "read" in the session
// catalog are callable; meta-tools and recursive self-invocations are always rejected, and an
// optional WriteHook extension point reserves single-write passthrough into the host's approval
// chain without enabling concurrent or batch writes.
//
// Because this package is a newly declared library under Persona's domain-layer rules, every
// exported struct keeps its fields unexported (constructed via constructors/options and read via
// methods) and no named primitive types are declared.
//
//persona:layer library
package codemode
