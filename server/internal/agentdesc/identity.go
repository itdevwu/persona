package agentdesc

// Family identifies an Agent independently of the launcher alias and account.
type Family string

// Protocol is how an adapter drives an Agent (terminal, ACP, app-server, ...).
// A single family can support several protocols on the same machine.
type Protocol string

// AdapterKey identifies one family/protocol adapter registration.
type AdapterKey struct {
	Family   Family
	Protocol Protocol
}

// Canonical family ids. The string values are the stable agent vocabulary
// carried on the wire and pinned by launcher decisions; do not rename them.
const (
	FamilyClaude Family = "claude"
	FamilyCodex  Family = "codex"
	FamilyAgy    Family = "agy"
	// FamilyAGY is the spelling used by the built-in descriptor table.
	FamilyAGY           = FamilyAgy
	FamilyCursor Family = "cursor"
	FamilyTraex  Family = "traex"
	FamilyPi     Family = "pi"
	FamilyOmp    Family = "omp"
)

// Preferred driver protocols. AdapterKey.Protocol is the driver mechanism, not
// the API wire protocol (the latter lives in RuntimeProfile.WireProtocols).
const (
	// ProtocolCLI is the one-shot/terminal CLI mechanism. It has the same value
	// as ProtocolHeadlessCLI used by the model.run registry.
	ProtocolCLI Protocol = "cli"
	// ProtocolHeadlessCLI is the one-shot CLI protocol used by model.run.
	ProtocolHeadlessCLI = ProtocolCLI
	// ProtocolAppServer is a long-lived app-server protocol (Codex).
	ProtocolAppServer Protocol = "app-server"
	// ProtocolACP is the Agent Client Protocol (Antigravity).
	ProtocolACP Protocol = "acp"
)
