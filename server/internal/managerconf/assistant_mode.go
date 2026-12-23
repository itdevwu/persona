package managerconf

import "encoding/json"

// AssistantModeService is the assistant.mode value for a built-in manager running as a service of its own.
const AssistantModeService = "service"

// SetFreshAssistantMode applies a new install's assistant.mode: service when setup installs the built-in manager's
// service (service true), else the default (child). A mode already in the file stays, except when force asks for
// service over a child written there. assistant.external is left alone: the built-in manager runs elsewhere then.
func SetFreshAssistantMode(o *Object, service, force bool) error {
	a, err := o.Object("assistant")
	if err != nil {
		return err
	}
	if a == nil {
		a = &Object{}
	}
	var external bool
	if raw, ok := a.Get("external"); ok && json.Unmarshal(raw, &external) == nil && external {
		return nil
	}
	var mode string
	if raw, ok := a.Get("mode"); ok {
		_ = json.Unmarshal(raw, &mode)
	}
	if !service || mode == AssistantModeService || (mode != "" && !force) {
		return nil
	}
	if err := a.Set("mode", AssistantModeService); err != nil {
		return err
	}
	o.SetObject("assistant", a)
	return nil
}
