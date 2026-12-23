package donealert_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// doneAlert is the root production wrapper, including its session-derived inputs.
func doneAlert(l i18n.Lang, sess proto.Session) (head, text string) {
	ask := sess.Asks
	if w := sess.Work; w != nil && w.Phase == proto.WorkBlocked && w.Line != "" {
		ask = w.Line
	}
	return donealert.In(l, sess, spacework.SpaceOf(sess) != "", ask,
		assistantwire.InterruptedSummary, turnrecovery.CleanWorkerProcessExit(sess))
}

// A health conversation's finished turn is pushed without its words or title; another's says them as before.
func TestHealthDonePushHidesContent(t *testing.T) {
	head, text := doneAlert(i18n.ZhHans, proto.Session{Title: "血压", Cwd: "/home/me/.persona/health", LastText: "这周平均 150/95"})
	if strings.Contains(head, "血压") || strings.Contains(text, "150") || !strings.Contains(head, "健康") {
		t.Fatalf("health done: %q %q", head, text)
	}
	if head, text := doneAlert(i18n.ZhHans, proto.Session{Title: "周报", Cwd: "/home/me/.persona/assistant", LastText: "写好了"}); head != "周报" || text != "写好了" {
		t.Fatalf("assistant's done: %q %q", head, text)
	}
}

// The main chat's push for a turn that wrote a long report, called agent_send and closed with a short line: the node
// puts the turn's answer from the report on in the row's LastText (node assistantAnswer), and the body is that, so the
// report is what the lock screen shows first.
func TestDoneAlertBodyStartsWithTheReport(t *testing.T) {
	row := "今天的进展：第一项已经合并，第二项在等 CI，第三项需要你决定是否上线。 已经发给它了。"
	_, text := doneAlert(i18n.ZhHans, proto.Session{Title: "主对话", Cwd: "/home/me/.persona/assistant", LastText: row})
	if !strings.HasPrefix(text, "今天的进展") || !strings.HasSuffix(text, "已经发给它了。") {
		t.Fatalf("body %q", text)
	}
}
