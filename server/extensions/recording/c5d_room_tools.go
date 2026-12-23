package recordingext

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

type c5dRoomToolResult struct {
	Text    string          `json:"text"`
	Failed  bool            `json:"failed,omitempty"`
	Sources json.RawMessage `json:"sources,omitempty"`
}

// c5dRoomDataPort is the narrow host read surface for the three tools whose data and credentials remain host-side.
type c5dRoomDataPort interface {
	RoomEarlier(context.Context, string, json.RawMessage) (sessionport.RoomToolResult, error)
	RoomArtifacts(context.Context, string, json.RawMessage) (sessionport.RoomToolResult, error)
	RoomReadDoc(context.Context, string, json.RawMessage) (sessionport.RoomToolResult, error)
}

type c5dRoomMetaReader interface {
	ReadMeta(context.Context, string) (*docwriter.Meta, error)
}

type c5dRoomPhotoNoter interface {
	PhotoNote(context.Context, string, int, string) error
}

type c5dLiveUpdater interface {
	UpdateLive(context.Context, string, func(*docwriter.Live) (bool, error)) (docwriter.Live, error)
}

// serveC5dRoomTool executes one of the seven closed meeting-room tools for the recording identity the host resolved
// from its authoritative room/guest binding. It never accepts a recording id in the tool arguments or arbitrary host
// commands. The Manager has already admitted and generation-pinned the call.
func (a *runtimeApp) serveC5dRoomTool(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	release, err := a.gate.admit()
	if err != nil {
		writeGatewayError(w, http.StatusServiceUnavailable, "recording_draining", "recording extension is draining")
		return
	}
	defer release()
	id, name := r.URL.Query().Get("id"), r.URL.Query().Get("name")
	if id == "" || len(id) > 128 || !c5dRoomToolName(name) {
		writeGatewayError(w, http.StatusBadRequest, "invalid_request", "a bounded recording id and closed tool name are required")
		return
	}
	var args json.RawMessage
	// Decode the raw JSON value without constraining tool-specific fields here; each tool validates its own shape.
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&args); err != nil {
		writeGatewayError(w, http.StatusBadRequest, "invalid_request", "invalid tool arguments")
		return
	}
	out := a.runC5dRoomTool(r.Context(), id, name, args)
	writeJSON(w, http.StatusOK, out)
}

func c5dRoomToolName(name string) bool {
	switch name {
	case "meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set",
		"meeting_highlights_set", "meeting_artifacts", "meeting_read_doc":
		return true
	default:
		return false
	}
}

func c5dRoomFailure(text string) c5dRoomToolResult {
	return c5dRoomToolResult{Text: text, Failed: true}
}

func (a *runtimeApp) runC5dRoomTool(ctx context.Context, id, name string, args json.RawMessage) c5dRoomToolResult {
	switch name {
	case "meeting_lines":
		return a.c5dMeetingLines(ctx, id, args)
	case "meeting_photo_note":
		return a.c5dPhotoNote(ctx, id, args)
	case "meeting_topics_set":
		return a.c5dTopicsSet(ctx, id, args)
	case "meeting_highlights_set":
		return a.c5dHighlightsSet(ctx, id, args)
	case "meeting_earlier", "meeting_artifacts", "meeting_read_doc":
		return a.c5dHostRoomTool(ctx, id, name, args)
	default:
		return c5dRoomFailure("unknown tool " + name)
	}
}

func (a *runtimeApp) c5dHostRoomTool(ctx context.Context, id, name string, args json.RawMessage) c5dRoomToolResult {
	unavailable := "the meeting's material is not available now"
	if a.roomData == nil {
		return c5dRoomFailure(unavailable)
	}
	var (
		out sessionport.RoomToolResult
		err error
	)
	switch name {
	case "meeting_earlier":
		out, err = a.roomData.RoomEarlier(ctx, id, args)
		unavailable = "earlier meetings are not available"
	case "meeting_artifacts":
		out, err = a.roomData.RoomArtifacts(ctx, id, args)
		unavailable = "this meeting's shared artifacts are not available now"
	case "meeting_read_doc":
		out, err = a.roomData.RoomReadDoc(ctx, id, args)
		unavailable = "could not read that document right now"
	default:
		return c5dRoomFailure("unknown tool " + name)
	}
	if err != nil {
		return c5dRoomFailure(unavailable)
	}
	return c5dRoomToolResult{Text: out.Text, Failed: out.Failed, Sources: out.Sources}
}

func (a *runtimeApp) c5dStartedAt(ctx context.Context, id string) time.Time {
	if reader, ok := a.docs.(c5dRoomMetaReader); ok {
		if meta, err := reader.ReadMeta(ctx, id); err == nil && meta != nil {
			return meta.StartedAt
		}
	}
	return time.Now()
}

func c5dLiveSegments(live docwriter.Live) []livealgo.Segment {
	out := make([]livealgo.Segment, 0, len(live.Segments))
	for _, s := range live.Segments {
		out = append(out, livealgo.Segment{Start: s.Start, End: s.End, Text: s.Text, Source: s.Source})
	}
	return out
}

func (a *runtimeApp) c5dMeetingLines(ctx context.Context, id string, args json.RawMessage) c5dRoomToolResult {
	var in struct {
		From *float64 `json:"from"`
		To   *float64 `json:"to"`
	}
	if len(args) > 0 && json.Unmarshal(args, &in) != nil {
		return c5dRoomFailure("from and to are seconds from the meeting's start")
	}
	live, err := a.readLiveDoc(ctx, id)
	if err != nil {
		return c5dRoomFailure("this meeting's lines are not available")
	}
	start := a.c5dStartedAt(ctx, id)
	zone := a.zone
	if zone == nil {
		zone = time.UTC
	}
	text := livealgo.MeetingLinesText(c5dLiveSegments(live), in.From, in.To, func(sec float64) string {
		return start.Add(time.Duration(sec * float64(time.Second))).In(zone).Format("15:04")
	})
	return c5dRoomToolResult{Text: text}
}

func (a *runtimeApp) c5dPhotoNote(ctx context.Context, id string, args json.RawMessage) c5dRoomToolResult {
	var in struct {
		Photo json.RawMessage `json:"photo"`
		Text  *string         `json:"text"`
	}
	if json.Unmarshal(args, &in) != nil || in.Text == nil {
		return c5dRoomFailure("photo (the photo's number) and text (the note) are required")
	}
	var n int
	if json.Unmarshal(in.Photo, &n) != nil || n < 1 {
		return c5dRoomFailure("photo is the photo's number, as its message names it")
	}
	noter, ok := a.docs.(c5dRoomPhotoNoter)
	if !ok {
		return c5dRoomFailure("this meeting's photos are not available now")
	}
	if err := noter.PhotoNote(ctx, id, n, *in.Text); err != nil {
		return c5dRoomFailure("this meeting's photos are not available now")
	}
	return c5dRoomToolResult{Text: "Noted. Write nothing in reply."}
}

func (a *runtimeApp) c5dTopicsSet(ctx context.Context, id string, args json.RawMessage) c5dRoomToolResult {
	var in struct {
		Topics *[]livealgo.Topic `json:"topics"`
	}
	if json.Unmarshal(args, &in) != nil || in.Topics == nil {
		return c5dRoomFailure("topics is required and is the whole list of the meeting's topics")
	}
	clean, err := livealgo.CleanTopics(*in.Topics)
	if err != nil {
		return c5dRoomFailure(err.Error() + ". Nothing was saved: send the whole list again within the limits.")
	}
	changed := false
	updater, ok := a.docs.(c5dLiveUpdater)
	if !ok {
		return c5dRoomFailure("this meeting's topics are not available now")
	}
	_, err = updater.UpdateLive(ctx, id, func(live *docwriter.Live) (bool, error) {
		rawBefore, _ := json.Marshal(live.Topics)
		rawAfter, _ := json.Marshal(clean)
		if string(rawBefore) == string(rawAfter) {
			return false, nil
		}
		live.Topics = make([]docwriter.LiveTopic, 0, len(clean))
		for _, topic := range clean {
			live.Topics = append(live.Topics, docwriter.LiveTopic{Title: topic.Title, State: string(topic.State), At: topic.At, Note: topic.Note})
		}
		live.TopicsAt = time.Now().UTC()
		live.TopicsRev++
		changed = true
		return true, nil
	})
	if err != nil {
		return c5dRoomFailure("this meeting's topics are not available now")
	}
	if changed {
		return c5dRoomToolResult{Text: "Topics saved."}
	}
	return c5dRoomToolResult{Text: "The topics are as they were: nothing changed."}
}

func (a *runtimeApp) c5dHighlightsSet(ctx context.Context, id string, args json.RawMessage) c5dRoomToolResult {
	var in struct {
		Highlights *[]json.RawMessage `json:"highlights"`
	}
	if json.Unmarshal(args, &in) != nil || in.Highlights == nil {
		return c5dRoomFailure("highlights is required and is the whole list of the meeting's highlights")
	}
	said := make([]livealgo.HighlightSaid, len(*in.Highlights))
	for i, raw := range *in.Highlights {
		var h struct {
			Text   *string `json:"text"`
			SaidAt *string `json:"said_at"`
		}
		if json.Unmarshal(raw, &h) != nil || h.Text == nil || h.SaidAt == nil {
			said[i].Malformed = true
			continue
		}
		said[i] = livealgo.HighlightSaid{Text: *h.Text, SaidAt: *h.SaidAt}
	}
	clean, err := livealgo.CleanHighlights(said)
	if err != nil {
		return c5dRoomFailure(err.Error() + ". Nothing was saved: send the whole list again within the limits.")
	}
	live, err := a.readLiveDoc(ctx, id)
	if err != nil {
		return c5dRoomFailure("this meeting's highlights are not available now")
	}
	resolved, err := livealgo.HighlightsResolved(clean, c5dLiveSegments(live), a.c5dStartedAt(ctx, id), a.zone)
	if err != nil {
		return c5dRoomFailure(err.Error())
	}
	changed := false
	updater, ok := a.docs.(c5dLiveUpdater)
	if !ok {
		return c5dRoomFailure("this meeting's highlights are not available now")
	}
	_, err = updater.UpdateLive(ctx, id, func(current *docwriter.Live) (bool, error) {
		before, _ := json.Marshal(current.Highlights)
		after := make([]docwriter.LiveHighlight, 0, len(resolved))
		for _, h := range resolved {
			after = append(after, docwriter.LiveHighlight{Text: h.Text, At: h.At, End: h.End})
		}
		rawAfter, _ := json.Marshal(after)
		if string(before) == string(rawAfter) {
			return false, nil
		}
		current.Highlights = after
		current.HighlightsAt = time.Now().UTC()
		current.HighlightsRev++
		changed = true
		return true, nil
	})
	if err != nil {
		return c5dRoomFailure("this meeting's highlights are not available now")
	}
	if changed {
		return c5dRoomToolResult{Text: "Highlights saved."}
	}
	return c5dRoomToolResult{Text: "The highlights are as they were: nothing changed."}
}
