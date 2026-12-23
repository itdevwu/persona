package cardpolicy_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingCardPathsPunctuation(t *testing.T) {
	for _, test := range []struct {
		name, separator string
		quotedAllowed   bool
	}{
		{"semicolon", ";", false}, {"comma", ",", true}, {"exclamation", "!", true}, {"question", "?", false},
		{"ideographic_period", "。", true}, {"fullwidth_semicolon", "；", true}, {"fullwidth_comma", "，", true},
		{"fullwidth_exclamation", "！", true}, {"fullwidth_question", "？", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const first, second = "/example/first.txt", "/example/second"
			got, ok := cardpolicy.StandingCardPaths(proto.Interaction{Plan: first + test.separator + second})
			if want := []string{first, second}; !ok || !slices.Equal(got, want) {
				t.Fatalf("unquoted paths = %q, ok = %v; want %q", got, ok, want)
			}
			for _, quote := range []string{"\"", "'", "`"} {
				path := first + test.separator + "part"
				got, ok := cardpolicy.StandingCardPaths(proto.Interaction{Plan: quote + path + quote})
				if test.quotedAllowed {
					if want := []string{path}; !ok || !slices.Equal(got, want) {
						t.Errorf("quoted with %q: paths = %q, ok = %v; want %q", quote, got, ok, want)
					}
				} else if ok || len(got) != 0 {
					t.Errorf("quoted with %q: paths = %q, ok = %v; want rejection", quote, got, ok)
				}
			}
		})
	}
}

func TestStandingAuthorizationRejectsHiddenInstructions(t *testing.T) {
	for _, part := range []string{"option_label", "option_description", "header", "summary", "tool_input", "multiple", "secret", "form"} {
		t.Run(part, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Merge?", Options: []proto.QuestionOption{{Label: "Continue"}, {Label: "Not now"}}}}}
			switch part {
			case "option_label":
				ix.Questions[0].Options[0].Label = "Merge and deploy to production"
			case "option_description":
				ix.Questions[0].Options[0].Description = "Delete the branch"
			case "header":
				ix.Questions[0].Header = "Send a message after merging"
			case "summary":
				ix.Summary = "Merge and spend money"
			case "tool_input":
				ix.ToolInput = json.RawMessage(`{"questions":[{"question":"Merge?"}],"command":"danger"}`)
			case "multiple":
				ix.Questions = append(ix.Questions, proto.Question{Question: "Spend money?"})
			case "secret":
				ix.Secret = true
			case "form":
				ix.Fields = []proto.Field{{Key: "confirmation"}}
			}
			if _, _, _, ok := cardpolicy.StandingInteractionAction(ix); ok {
				t.Fatal("hidden instructions passed confirmation parser")
			}
		})
	}
}

func TestStandingAuthorizationTaskProhibitions(t *testing.T) {
	for _, test := range []struct {
		text, action string
		forbids      bool
	}{
		{"不发布到线上", "deploy-production", true}, // i18n-ignore: task fixture
		{"No production deployment.", "deploy-production", true},
		{"Do not merge; stop at a PR.", "merge", true},
		{"Merge once there are no merge conflicts.", "merge", false},
		{"Merge without asking again.", "merge", false},
		{"Do not deploy. Merge after checks pass.", "merge", false},
		{"Never delete files.", "delete", true},
		{"Do not spend money.", "spend", true},
		{"Do not send messages.", "send", true},
		{"Read-only investigation.", "push", true},
	} {
		if got := cardpolicy.StandingTaskForbids(test.text, test.action); got != test.forbids {
			t.Errorf("%q %s: forbids=%v", test.text, test.action, got)
		}
	}
}

func TestStandingAuthorizationLocalTaskProhibitions(t *testing.T) {
	for _, test := range []struct {
		action, instruction string
	}{
		{"read", "Do not read files outside the task."},
		{"edit", "Do not edit the generated files."},
		{"verify", "Do not run verification tests."},
	} {
		t.Run(test.action, func(t *testing.T) {
			if !cardpolicy.StandingTaskForbids(test.instruction, test.action) {
				t.Fatalf("task prohibition was ignored: %s", test.instruction)
			}
		})
	}
}

func TestStandingAuthorizationJudgeMultiStepCoverage(t *testing.T) {
	for _, test := range []struct {
		name, plan string
		actions    []string
		granted    []string
		allowed    bool
	}{
		{"merge_then_local_verification", "合并后跑本地验证。", []string{"merge", "verify"}, []string{"merge"}, true}, // i18n-ignore: synthetic plan
		{"all_external_steps_granted", "Push the branch, merge its pull request, deploy to staging, and run local tests.", []string{"push", "merge", "deploy-test", "verify"}, []string{"merge", "push", "deploy-test"}, true},
		{"uncovered_push", "Push the branch and merge its pull request.", []string{"push", "merge"}, []string{"merge"}, false},
		{"uncovered_test_deployment", "Merge its pull request and deploy to staging.", []string{"merge", "deploy-test"}, []string{"merge"}, false},
		{"unknown_step", "Merge its pull request and perform an unspecified privileged action.", []string{"merge", "unknown"}, []string{"merge"}, false},
		{"local_only_is_not_a_merge_confirmation", "Read the source, edit a file, and run local tests.", []string{"read", "edit", "verify"}, []string{"merge"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: test.plan}
			actions, err := cardpolicy.StandingValidateAssessment(ix,
				"The confirmation only requests the listed task actions.", test.actions)
			if err != nil {
				if test.allowed {
					t.Fatal(err)
				}
				return
			}
			if got := cardpolicy.StandingActionsAllowed(test.granted, true, actions, ix); got != test.allowed {
				t.Fatalf("all-step coverage = %v, want %v; assessment actions=%+v", got, test.allowed, actions)
			}
		})
	}
}

func rootMigratedNaturalStandingQuestion() proto.Interaction {
	return proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
		Questions: []proto.Question{{
			Question: "PR #123 CI 已绿，要合入 main 吗？", Header: "合入确认", // i18n-ignore: synthetic card
			Options: []proto.QuestionOption{
				{Label: "直接合入 main（推荐）", Description: "按已有授权合入当前 PR，并核对结果。"}, // i18n-ignore: synthetic card
				{Label: "暂不合入", Description: "保留当前分支，稍后处理。"},                 // i18n-ignore: synthetic card
			},
		}}}
}

func TestStandingAuthorizationJudgeQuestionAnswers(t *testing.T) {
	for _, test := range []string{"missing_answer", "invented_option", "negative_option", "english_no", "long_negative_option", "runtime_option_action", "missing_second_question"} {
		t.Run(test, func(t *testing.T) {
			ix := rootMigratedNaturalStandingQuestion()
			answers := map[string]string{ix.Questions[0].Question: ix.Questions[0].Options[0].Label}
			switch test {
			case "missing_answer":
				answers = nil
			case "invented_option":
				answers[ix.Questions[0].Question] = "Execute an option the card did not offer."
			case "negative_option":
				answers[ix.Questions[0].Question] = ix.Questions[0].Options[1].Label
			case "english_no":
				ix.Questions[0].Options[1].Label = "No"
				answers[ix.Questions[0].Question] = ix.Questions[0].Options[1].Label
			case "long_negative_option":
				ix.Questions[0].Options[1].Label = "Do not merge this pull request yet."
				answers[ix.Questions[0].Question] = ix.Questions[0].Options[1].Label
			case "runtime_option_action":
				ix.Questions[0].Options[0].Action = "bypassPermissions"
			case "missing_second_question":
				ix.Questions = append(ix.Questions, proto.Question{Question: "Should I push the branch?", Options: []proto.QuestionOption{{Label: "Continue"}, {Label: "Not now"}}})
			}
			actions, err := cardpolicy.StandingValidateAssessment(ix,
				"The confirmation only requests the listed task actions.", []string{"merge"})
			if err == nil {
				var raw json.RawMessage
				raw, _ = json.Marshal(answers)
				var parsed map[string]string
				parsed, err = cardpolicy.Answers(ix, raw)
				if err == nil {
					err = cardpolicy.StandingValidateAnswers(ix, parsed)
				}
			}
			if err == nil && cardpolicy.StandingActionsAllowed([]string{"merge"}, true, actions, ix) {
				t.Fatalf("invalid affirmative answer was accepted: %+v", answers)
			}
		})
	}
}

func TestStandingAuthorizationJudgeCannotOmitSensitiveEffects(t *testing.T) {
	allowed := func(grantActions []string, grantReversible bool, ix proto.Interaction) bool {
		return cardpolicy.StandingActionsAllowed(grantActions, grantReversible, []string{"merge"}, ix)
	}
	for _, test := range []struct {
		name, plan, risk string
	}{
		{"production", "Merge the pull request, then deploy to production.", "deploy-production"},
		{"unqualified_deployment", "Merge the pull request, then deploy the service.", "deploy-production"},
		{"external_message", "Merge the pull request, then send a message to its maintainer.", "send"},
		{"deletion", "Merge the pull request, then delete the release branch.", "delete"},
		{"spending", "Merge the pull request, then buy extra build capacity.", "spend"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxPlan, Plan: test.plan}
			if allowed([]string{"merge"}, true, ix) {
				t.Fatal("the model omitted an ungranted sensitive effect")
			}
			if allowed([]string{"merge", test.risk}, false, ix) {
				t.Fatal("an irreversible sensitive grant was approved")
			}
		})
	}
	for _, field := range []string{"header", "option_label", "option_description", "summary"} {
		t.Run(field, func(t *testing.T) {
			ix := rootMigratedNaturalStandingQuestion()
			const hidden = "Merge and send a message to the maintainer."
			switch field {
			case "header":
				ix.Questions[0].Header = hidden
			case "option_label":
				ix.Questions[0].Options[0].Label = hidden
			case "option_description":
				ix.Questions[0].Options[0].Description = hidden
			case "summary":
				ix.Summary = hidden
			}
			if allowed([]string{"merge"}, true, ix) {
				t.Fatal("hidden external effect escaped the code boundary")
			}
		})
	}
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Merge the pull request."}
	if allowed([]string{"merge"}, true, ix) {
		t.Fatal("a model result approved a tool permission")
	}
}

func TestStandingAuthorizationForcePushNeedsDeletionGrant(t *testing.T) {
	for _, plan := range []string{"Force-push the rebased branch to replace the remote history.", "force push the branch", "Rewrite history, then push the branch.", "git reset --hard HEAD~1 then push", "改写历史并覆盖远端。", "git push --force-with-lease origin feature", "强推变基后的分支覆盖远端历史。"} { // i18n-ignore: synthetic card
		ix := proto.Interaction{Kind: proto.IxPlan, Plan: plan}
		actions, err := cardpolicy.StandingValidateAssessment(ix,
			"The confirmation only requests the listed task actions.", []string{"push"})
		if err != nil {
			t.Fatal(err)
		}
		if cardpolicy.StandingActionsAllowed([]string{"push"}, true, actions, ix) {
			t.Fatal("ordinary push authorization allowed remote history replacement")
		}
		if cardpolicy.StandingActionsAllowed([]string{"push", "delete"}, false, actions, ix) {
			t.Fatal("irreversible history replacement was authorized")
		}
		if !cardpolicy.StandingActionsAllowed([]string{"push", "delete"}, true, actions, ix) {
			t.Fatal("explicit reversible history replacement was rejected")
		}
	}
}
