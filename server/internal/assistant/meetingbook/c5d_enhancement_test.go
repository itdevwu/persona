package meetingbook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type parityEnhancementTransport struct {
	speakerIDs []string
	regen      []bool
}

func (t *parityEnhancementTransport) ImportSpeakerTurns(rawID string, _ any, _ time.Time) (bool, error) {
	t.speakerIDs = append(t.speakerIDs, rawID)
	return true, nil
}

func (t *parityEnhancementTransport) ArmRegeneration(_ string, silent bool) error {
	t.regen = append(t.regen, silent)
	return nil
}

func TestRecordingC5dEnhancementParity(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := &kb.Engine{Store: store}
	runtime := NewRecordingRuntime(true, WriterCandidate, nil)
	runtime.BindCandidateRun("run-1", 1)
	runtime.SetCandidateReady("run-1", 1, true)
	transport := &parityEnhancementTransport{}
	runtime.SetEnhancementTransport(transport)
	provider := NewCandidateEnhancement(engine, runtime)
	const id = "22222222-2222-4222-8222-222222222222"

	changed, err := provider.ImportSpeakerTurns(id, recordingwire.SpeakerTurnsImportRequest{}, time.Now())
	if err != nil || !changed || len(transport.speakerIDs) != 1 || transport.speakerIDs[0] != id {
		t.Fatalf("speaker import: changed=%v err=%v ids=%v", changed, err, transport.speakerIDs)
	}

	pcm := make([]byte, 16000)
	dir := filepath.Join(store.Dir, kb.KindRecording, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(recordingwire.Recording{ID: recordingwire.ID(id), Kind: kb.RecordingDay, StartedAt: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range pcm {
		pcm[i] = byte(i%251 + 1)
	}
	if _, err := store.AudioAppendDayFirstChunk(id, 0, pcm, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	held, err := provider.AudioHeld(id)
	if err != nil || len(held) == 0 {
		t.Fatalf("audio held: spans=%v err=%v", held, err)
	}
	read := make([]byte, len(pcm))
	n, err := provider.AudioRead(id, 0, read)
	if err != nil || n != len(pcm) || string(read[:n]) != string(pcm) {
		t.Fatalf("audio read: n=%d err=%v", n, err)
	}
	staging, err := provider.AudioStaging(id)
	if err != nil || staging.Until.IsZero() {
		t.Fatalf("audio staging: meta=%+v err=%v", staging, err)
	}
	if err := provider.AskMinutes(id); err != nil {
		t.Fatal(err)
	}
	if err := provider.AskMinutesSilent(id, true); err != nil {
		t.Fatal(err)
	}
	if len(transport.regen) != 2 || transport.regen[0] || !transport.regen[1] {
		t.Fatalf("regeneration silent flags = %v, want [false true]", transport.regen)
	}
	if err := provider.AckRecordingAudio(id, held); err != nil {
		t.Fatalf("ack recording audio: %v", err)
	}
}
