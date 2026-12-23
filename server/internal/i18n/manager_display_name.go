package i18n

// BuiltinAssistantSeedName is the seeded stored name of the built-in assistant: the Chinese word for "assistant",
// created by the manager setup when unrenamed. Existing hubs keep that stored value, so display projection recognizes
// it and localizes it unless the owner explicitly renamed the assistant.
const BuiltinAssistantSeedName = "助手" // i18n-ignore: seed name created by assistant_process.go / setup_manager.go when unrenamed

// ManagerDisplayName projects a manager's name for the request language. For the built-in manager whose stored name
// is still the untouched seed and which was never explicitly renamed, it returns the localized default
// (hub-managers.builtin_assistant_name). Every other name — an owner-chosen name (including an explicit choice of the
// seed literal), or a non-built-in manager — is returned as stored.
func ManagerDisplayName(l Lang, builtin bool, name string, explicitlyRenamed bool) string {
	if builtin && !explicitlyRenamed && name == BuiltinAssistantSeedName {
		return T(l, "hub-managers.builtin_assistant_name")
	}
	return name
}
