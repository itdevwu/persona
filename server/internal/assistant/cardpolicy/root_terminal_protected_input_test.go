package cardpolicy_test

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A terminal's protected input never reaches a supervisor: only a choice's question and plain labels can go there.
func TestLarkTerminalProtectedInput(t *testing.T) {
	const privateText = "SYNTHETIC-PRIVATE-VALUE"
	ix := proto.Interaction{Kind: proto.IxScreen, Screen: privateText, Dialog: &screen.Dialog{
		Question: "Which edition?", Detail: privateText,
		Options: []screen.Option{{Key: "1", Label: "Pocket", Detail: privateText}, {Key: "2", Kind: screen.KindTypeSomething, Label: "Other", Text: privateText}},
	}}
	if !cardpolicy.Routable(ix, true) || strings.Contains(ownercard.TerminalQuestionText(ix), privateText) {
		t.Fatal("only a choice's question and plain labels can go to its supervisor")
	}
	for name, change := range map[string]func(*proto.Interaction){
		"raw":     func(v *proto.Interaction) { v.Dialog = nil },
		"secret":  func(v *proto.Interaction) { v.Secret = true },
		"private": func(v *proto.Interaction) { v.Private = true },
		"form":    func(v *proto.Interaction) { v.Fields = []proto.Field{{}} },
	} {
		v, d := ix, *ix.Dialog
		v.Dialog = &d
		change(&v)
		if cardpolicy.Routable(v, true) {
			t.Errorf("%s prompt went to a supervisor", name)
		}
	}
	// A command approval, a warning and a countdown are the supervisor's to decide (#13752's rule for permissions);
	// the plain-question wording (ownercard.TerminalQuestion) is for the ordinary choice only.
	for name, change := range map[string]func(*proto.Interaction){
		"command":  func(v *proto.Interaction) { v.Dialog.Command = "example" },
		"warning":  func(v *proto.Interaction) { v.Dialog.Warning = "warning" },
		"deadline": func(v *proto.Interaction) { v.Dialog.DeadlineAction = screen.DeadlineDeny },
	} {
		v, d := ix, *ix.Dialog
		v.Dialog = &d
		change(&v)
		if !cardpolicy.Routable(v, true) || ownercard.TerminalQuestion(v) || ownercard.Screen(v) != "" {
			t.Errorf("%s prompt: routable %v, ordinary %v, user's %q", name, cardpolicy.Routable(v, true), ownercard.TerminalQuestion(v), ownercard.Screen(v))
		}
	}
	for _, fixture := range []string{"claude-2.1.322-bypass-confirm-160.txt", "claude-2.1.312-trust-162.txt"} {
		plain, err := os.ReadFile("../../screen/testdata/" + fixture)
		if err != nil {
			t.Fatal(err)
		}
		ix.Dialog = screen.ParseDialog(string(plain))
		// Held by the supervisor (never pushed on its own), but only the owner answers it: ask_escalate.
		if ix.Dialog == nil || !cardpolicy.Routable(ix, true) || ownercard.Screen(ix) == "" || ownercard.TerminalQuestion(ix) {
			t.Errorf("%s permission should remain the owner's to answer", fixture)
		}
	}
}
