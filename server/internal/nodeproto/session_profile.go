package nodeproto

// AssistantSystemPrompt announces that assistant.send, assistant.warm, session.send,
// and assistant.model honor the manager-attested system_prompt layer (joined after
// supervision and style instructions into the single appended system layer, isolated by
// execution fingerprint, and never stripping core safety guardrails).
const AssistantSystemPrompt = "assistant_system_prompt_v1"

func init() { Announced = append(Announced, AssistantSystemPrompt) }
