package sessionport

import (
	"context"
	"encoding/json"
)

const (
	pathRoomEarlier   = "/session/recording/room/earlier"
	pathRoomArtifacts = "/session/recording/room/artifacts"
	pathRoomReadDoc   = "/session/recording/room/read-doc"
)

type roomToolResult struct {
	Text    string          `json:"text"`
	Failed  bool            `json:"failed"`
	Sources json.RawMessage `json:"sources,omitempty"`
}

// RoomToolResult is the host-rendered output of one read-only meeting room tool. Sources is a JSON array of the
// earlier meetings and projects made visible by meeting_earlier.
type RoomToolResult = roomToolResult

type roomToolRequest struct {
	RecordingID string          `json:"recording_id"`
	Args        json.RawMessage `json:"args,omitempty"`
}

func (c *Client) roomTool(ctx context.Context, path, recording string, args json.RawMessage) (RoomToolResult, error) {
	var out RoomToolResult
	err := c.call(ctx, path, roomToolRequest{RecordingID: recording, Args: args}, &out)
	return out, err
}

// RoomEarlier serves meeting_earlier through the generation-bound host port.
func (c *Client) RoomEarlier(ctx context.Context, recording string, args json.RawMessage) (RoomToolResult, error) {
	return c.roomTool(ctx, pathRoomEarlier, recording, args)
}

// RoomArtifacts serves meeting_artifacts through the host's durable artifact book and prompts.
func (c *Client) RoomArtifacts(ctx context.Context, recording string, args json.RawMessage) (RoomToolResult, error) {
	return c.roomTool(ctx, pathRoomArtifacts, recording, args)
}

// RoomReadDoc serves meeting_read_doc through the host's read-only document readers and sensitivity filter.
func (c *Client) RoomReadDoc(ctx context.Context, recording string, args json.RawMessage) (RoomToolResult, error) {
	return c.roomTool(ctx, pathRoomReadDoc, recording, args)
}
