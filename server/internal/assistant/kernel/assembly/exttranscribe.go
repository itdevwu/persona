package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttranscribe"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// ExtTranscribePorts are the transcription books and target the extensions' jobs ask for. The exported alias names
// an unexported constructor record, keeping the composition API explicit without adding an exported-field record to
// the domain ratchet.
type ExtTranscribePorts = extTranscribePorts

type extTranscribePorts struct {
	Jobs                func() *exttranscribe.Jobs
	Transcribers        func() exttranscribe.Transcribers
	TranscriptionTarget func(ctx context.Context) (string, error)
}

// NewExtTranscribe constructs the extensions' transcription jobs on the root's narrow ports.
func NewExtTranscribe(base platform.Base, infoTimeout time.Duration, p ExtTranscribePorts) *exttranscribe.Component {
	return exttranscribe.New(extTranscribeHost{Base: base, extTranscribePorts: p}, infoTimeout)
}

type extTranscribeHost struct {
	platform.Base
	extTranscribePorts
}

func (h extTranscribeHost) Jobs() *exttranscribe.Jobs { return h.extTranscribePorts.Jobs() }
func (h extTranscribeHost) Transcribers() exttranscribe.Transcribers {
	return h.extTranscribePorts.Transcribers()
}

func (h extTranscribeHost) TranscriptionTarget(ctx context.Context) (string, error) {
	return h.extTranscribePorts.TranscriptionTarget(ctx)
}
