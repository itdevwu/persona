package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// mail_save_attachment is answered here, on the machine the agent runs on: the manager fetches the attachment (the
// mail.attachment request, at most proto.MaxMailAttachment, only for a caller the mail connector offers the tool to)
// and this node writes it under its own data directory, <data dir>/attachments/mail/<dir>/<file>
// (docs/extensions/mail.md "Saving attachments"). The agent picks only a relative subfolder and the file name comes
// from the mail's sender, so both are cleaned: nothing lands outside that folder, nothing is overwritten.

// toolMailSaveAttachment is mail.ToolSaveAttachment (a test keeps them equal; the node does not take in the mail
// package for it).
const toolMailSaveAttachment = "mail_save_attachment"

// mailAttachmentRoot is where saved attachments go (swapped out by tests).
var mailAttachmentRoot = func() string { return filepath.Join(identity.HomeDir(), "attachments", "mail") }

// saveMailAttachment is the tool for this node's caller: session is its conversation, assistant and guest what the
// caller is, passed on so the manager can check them as it does an mcp.call.
func (n *Node) saveMailAttachment(ctx context.Context, args json.RawMessage, session string, assistant, guest bool) proto.ToolResult {
	if n.isVisitorSession(session) || !n.localToolVisible(ctx, session, toolMailSaveAttachment) {
		return toolVisibilityDenied()
	}
	return nodekit.SaveMailAttachment(ctx, mailAttachmentRoot(), args, func(ctx context.Context, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
		var out proto.MailAttachment
		if n.peer == nil {
			return out, errors.New("Persona hub is not connected")
		}
		req.SessionID, req.Assistant, req.Guest = session, assistant, guest
		err := n.peer.Call(ctx, proto.MethodMailAttachment, req, &out)
		return out, err
	})
}
