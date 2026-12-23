package orchestrator

import (
	"bytes"
	"errors"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexRolloutUsageAccount reads the latest usable rate limits from a rollout.
func CodexRolloutUsageAccount(path string, now time.Time) (proto.UsageAccount, bool) {
	sample, ok := lastCodexRolloutSample(path)
	if !ok || now.Sub(sample.At) > MaxAge {
		return proto.UsageAccount{}, false
	}
	windows := usagequota.LiveWindows(sample.Windows, now)
	if len(windows) == 0 {
		return proto.UsageAccount{}, false
	}
	return proto.UsageAccount{Provider: "codex", Name: usagequota.CodexAccountName(sample.Plan), Plan: sample.Plan,
		Windows: windows, CreditsAvailable: sample.CreditsAvailable, SampledAt: sample.At, ReadingSource: proto.UsageReadingRollout}, true
}

// lastCodexRolloutSample returns the newest token_count rate limits in the tail of a rollout.
func lastCodexRolloutSample(path string) (usagequota.CodexLimitSample, bool) {
	const tailBytes = 512 << 10
	f, err := os.Open(path)
	if err != nil {
		return usagequota.CodexLimitSample{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return usagequota.CodexLimitSample{}, false
	}
	off := max(0, st.Size()-tailBytes)
	buf := make([]byte, st.Size()-off)
	got, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return usagequota.CodexLimitSample{}, false
	}
	buf = buf[:got]
	if off > 0 { // the first line of the tail is cut
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return usagequota.CodexLimitSample{}, false
		}
		buf = buf[i+1:]
	}
	return usagequota.LastCodexSampleFromTail(buf)
}
