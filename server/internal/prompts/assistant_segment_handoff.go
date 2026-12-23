package prompts

// SegmentHistoryLimit includes the immediately preceding session.
const SegmentHistoryLimit = 5

// Sessions lists previous sessions newest first, including handoffs saved before Older was added.
func (h SegmentHandoff) Sessions() []EngineHandoffTranscript {
	if h.Previous.Session == "" {
		return nil
	}
	return append([]EngineHandoffTranscript{h.Previous}, h.Older[:min(len(h.Older), SegmentHistoryLimit-1)]...)
}
