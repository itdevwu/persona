package cmdrules

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const noVerdict proto.CommandGateAction = ""

// ruleAction evaluates rules on command as an owner conversation in mode, with allow rules eligible.
func ruleAction(rules []proto.CommandGateRule, mode, command string) proto.CommandGateAction {
	verdict, _ := matchCommandGateRules(rules, commandGateRuleRequest{
		rawCommand:     command,
		cwd:            "/workspace/repo",
		home:           "/workspace",
		pathEnv:        "/nonexistent-bin",
		permissionMode: mode,
		allowEligible:  true,
	})
	return verdict.action
}

// The table of #39325: one rule this node cannot validate must not turn off the valid ones.
func TestInvalidRuleKeepsValidRules(t *testing.T) {
	t.Parallel()

	valid := []proto.CommandGateRule{
		{Name: "deny-terraform", Executable: "terraform", Action: proto.CommandGateActionDeny},
		{Name: "confirm-push", Prefix: []string{"git", "push"}, Action: proto.CommandGateActionConfirm},
		{Name: "confirm-delete", Regex: `ex DELETE /documents/`, Action: proto.CommandGateActionConfirm},
	}
	oversized := proto.CommandGateRule{Name: "oversized", Executable: "othertool",
		Regex: strings.Repeat("a", proto.MaxCommandGateRuleRegexBytes+1), Action: proto.CommandGateActionConfirm}
	unknownMode := proto.CommandGateRule{Name: "newer-mode", Executable: "othertool",
		Modes: []string{"modeFromANewerManager"}, Action: proto.CommandGateActionConfirm}

	sets := map[string][]proto.CommandGateRule{
		"valid_rules_only":           valid,
		"513_byte_regex_last":        append(append([]proto.CommandGateRule{}, valid...), oversized),
		"513_byte_regex_first":       append([]proto.CommandGateRule{oversized}, valid...),
		"unknown_mode_last":          append(append([]proto.CommandGateRule{}, valid...), unknownMode),
		"unknown_mode_first":         append([]proto.CommandGateRule{unknownMode}, valid...),
		"both_around_the_valid_ones": append(append([]proto.CommandGateRule{oversized}, valid...), unknownMode),
	}
	for name, rules := range sets {
		t.Run(name, func(t *testing.T) {
			for command, want := range map[string]proto.CommandGateAction{
				"terraform apply":          proto.CommandGateActionDeny,
				"git push origin main":     proto.CommandGateActionConfirm,
				"ex DELETE /documents/1":   proto.CommandGateActionConfirm,
				"ls -la":                   noVerdict,
				"ex GET /documents/1":      noVerdict,
				"git status && go version": noVerdict,
			} {
				if got := ruleAction(rules, proto.ModeBypass, command); got != want {
					t.Errorf("%q: got %q, want %q", command, got, want)
				}
			}
		})
	}
}

// What an invalid deny or confirm rule still asks about: its readable conditions narrow it, an unreadable one
// may match anything, and it never decides more than "ask".
func TestInvalidTighteningRuleAsksForWhatItMightCover(t *testing.T) {
	t.Parallel()

	const (
		ask  = proto.CommandGateActionConfirm
		none = noVerdict
	)
	badRegex := `[invalid(`
	longText := strings.Repeat("x", proto.MaxCommandGateRuleReasonBytes+1)
	longPrefix := append([]string{"kubectl"}, strings.Fields(strings.Repeat("w ", proto.MaxCommandGateRulePrefixWords))...)
	manyTools := make([]string, proto.MaxCommandGateRuleExecutables+1)
	for i := range manyTools {
		manyTools[i] = "kubectl"
	}
	cases := []struct {
		name string
		rule proto.CommandGateRule
		mode string
		want map[string]proto.CommandGateAction
	}{
		{"regex_unreadable_executable_narrows", proto.CommandGateRule{Executable: "kubectl", Regex: badRegex}, "",
			map[string]proto.CommandGateAction{"kubectl get pods": ask, "ls && kubectl get pods": ask, "ls -la": none}},
		{"regex_unreadable_prefix_narrows", proto.CommandGateRule{Prefix: []string{"git", "push"}, Regex: badRegex}, "",
			map[string]proto.CommandGateAction{"git push": ask, "git status": none}},
		{"regex_unreadable_path_glob_narrows", proto.CommandGateRule{PathGlob: "/prod/**", Regex: badRegex}, "",
			map[string]proto.CommandGateAction{"cat /prod/a": ask, "cat /dev-data/a": none}},
		{"regex_is_the_only_condition", proto.CommandGateRule{Regex: badRegex}, "",
			map[string]proto.CommandGateAction{"ls -la": ask, "echo 'unterminated": ask}},
		{"path_glob_unreadable_regex_narrows", proto.CommandGateRule{PathGlob: "/prod/a**", Regex: `\bapply\b`}, "",
			map[string]proto.CommandGateAction{"kubectl apply": ask, "kubectl get": none}},
		{"executable_unreadable", proto.CommandGateRule{Executable: "kube*"}, "",
			map[string]proto.CommandGateAction{"ls -la": ask}},
		{"one_of_executables_unreadable", proto.CommandGateRule{Executables: []string{"kubectl", "kube*"}}, "",
			map[string]proto.CommandGateAction{"kubectl get": ask, "ls -la": ask}},
		{"executable_readable_executables_not", proto.CommandGateRule{Executable: "kubectl", Executables: []string{""}}, "",
			map[string]proto.CommandGateAction{"ls -la": ask}},
		{"too_many_readable_executables", proto.CommandGateRule{Executables: manyTools}, "",
			map[string]proto.CommandGateAction{"kubectl get": ask, "ls -la": none}},
		{"prefix_words_before_the_unreadable_one_narrow", proto.CommandGateRule{Prefix: []string{"git", "push", " "}}, "",
			map[string]proto.CommandGateAction{"git push origin": ask, "git status": none}},
		{"prefix_first_word_unreadable", proto.CommandGateRule{Prefix: []string{"g*", "push"}}, "",
			map[string]proto.CommandGateAction{"ls -la": ask}},
		{"prefix_too_long", proto.CommandGateRule{Prefix: longPrefix}, "",
			map[string]proto.CommandGateAction{strings.Join(longPrefix, " "): ask, "kubectl get": none}},
		{"no_condition_this_node_knows", proto.CommandGateRule{}, "",
			map[string]proto.CommandGateAction{"ls -la": ask}},
		{"unknown_mode_may_be_this_one", proto.CommandGateRule{Executable: "kubectl", Modes: []string{proto.ModePlan, "newer"}}, "",
			map[string]proto.CommandGateAction{"kubectl get": ask, "ls -la": none}},
		{"unknown_mode_in_plan", proto.CommandGateRule{Executable: "kubectl", Modes: []string{"newer"}}, proto.ModePlan,
			map[string]proto.CommandGateAction{"kubectl get": ask, "ls -la": none}},
		{"known_modes_narrow", proto.CommandGateRule{Regex: badRegex, Modes: []string{proto.ModePlan}}, "",
			map[string]proto.CommandGateAction{"ls -la": none}},
		{"known_modes_narrow_in_plan", proto.CommandGateRule{Regex: badRegex, Modes: []string{proto.ModePlan}}, proto.ModePlan,
			map[string]proto.CommandGateAction{"ls -la": ask}},
		{"name_and_reason_do_not_affect_matching", proto.CommandGateRule{Executable: "kubectl", Name: longText, Reason: "a\nb" + longText}, "",
			map[string]proto.CommandGateAction{"kubectl get": ask, "ls -la": none}},
	}
	for _, tc := range cases {
		for _, action := range []proto.CommandGateAction{proto.CommandGateActionDeny, proto.CommandGateActionConfirm, "actionFromANewerManager"} {
			t.Run(tc.name+"/"+string(action), func(t *testing.T) {
				rule := tc.rule
				rule.Action = action
				mode := tc.mode
				if mode == "" {
					mode = proto.ModeBypass
				}
				for command, want := range tc.want {
					if got := ruleAction([]proto.CommandGateRule{rule}, mode, command); got != want {
						t.Errorf("%q: got %q, want %q", command, got, want)
					}
				}
			})
		}
	}
}

func TestInvalidRulePrecedence(t *testing.T) {
	t.Parallel()

	const badRegex = `[invalid(`
	invalid := func(action proto.CommandGateAction) proto.CommandGateRule {
		return proto.CommandGateRule{Name: "broken", Regex: badRegex, Action: action}
	}
	allowGit := proto.CommandGateRule{Name: "allow-git", Executable: "git", Action: proto.CommandGateActionAllow}
	denyPush := proto.CommandGateRule{Name: "deny-push", Prefix: []string{"git", "push"}, Action: proto.CommandGateActionDeny}

	for _, tc := range []struct {
		name  string
		rules []proto.CommandGateRule
		mode  string
		want  proto.CommandGateAction
	}{
		{"invalid_allow_is_dropped", []proto.CommandGateRule{invalid(proto.CommandGateActionAllow)}, proto.ModeBypass, noVerdict},
		{"allow_with_an_unknown_mode_is_dropped", []proto.CommandGateRule{{Executable: "git", Modes: []string{"newer"}, Action: proto.CommandGateActionAllow}}, proto.ModeBypass, noVerdict},
		{"invalid_allow_does_not_hide_a_later_deny", []proto.CommandGateRule{invalid(proto.CommandGateActionAllow), denyPush}, proto.ModeBypass, proto.CommandGateActionDeny},
		{"invalid_allow_does_not_block_a_later_allow", []proto.CommandGateRule{invalid(proto.CommandGateActionAllow), allowGit}, proto.ModeBypass, proto.CommandGateActionAllow},
		{"invalid_deny_blocks_a_later_allow", []proto.CommandGateRule{invalid(proto.CommandGateActionDeny), allowGit}, proto.ModeBypass, proto.CommandGateActionConfirm},
		{"earlier_allow_still_wins", []proto.CommandGateRule{allowGit, invalid(proto.CommandGateActionDeny)}, proto.ModeBypass, proto.CommandGateActionAllow},
		{"later_exact_deny_still_refuses", []proto.CommandGateRule{invalid(proto.CommandGateActionConfirm), denyPush}, proto.ModeBypass, proto.CommandGateActionDeny},
		{"later_exact_deny_still_refuses_in_plan", []proto.CommandGateRule{invalid(proto.CommandGateActionConfirm), denyPush}, proto.ModePlan, proto.CommandGateActionDeny},
		{"allow_never_applies_in_plan", []proto.CommandGateRule{allowGit, invalid(proto.CommandGateActionDeny)}, proto.ModePlan, proto.CommandGateActionConfirm},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ruleAction(tc.rules, tc.mode, "git push origin main"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A set over the count limit keeps every rule, the ones past the limit included.
func TestRulesOverTheCountLimitStillApply(t *testing.T) {
	t.Parallel()

	rules := make([]proto.CommandGateRule, 0, proto.MaxCommandGateRules+1)
	for range proto.MaxCommandGateRules {
		rules = append(rules, proto.CommandGateRule{Name: "filler", Executable: "othertool", Action: proto.CommandGateActionConfirm})
	}
	rules = append(rules, proto.CommandGateRule{Name: "deny-terraform", Executable: "terraform", Action: proto.CommandGateActionDeny})
	for command, want := range map[string]proto.CommandGateAction{
		"terraform apply": proto.CommandGateActionDeny,
		"othertool run":   proto.CommandGateActionConfirm,
		"ls -la":          noVerdict,
	} {
		if got := ruleAction(rules, proto.ModeBypass, command); got != want {
			t.Errorf("%q: got %q, want %q", command, got, want)
		}
	}
}

// Each rule set is reported once, naming the invalid rules, their reasons and what happens to them. Not parallel: the
// other tests compile enough sets to push this one out of the shared cache, and a set compiled anew is reported anew.
func TestInvalidRulesReportedOncePerSet(t *testing.T) {
	var (
		mu      sync.Mutex
		reports []string
	)
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, fmt.Sprintf(format, args...))
	}
	// The compiled sets are shared by the process: a set of its own keeps repeated runs independent.
	set := rand.Text()
	rules := []proto.CommandGateRule{
		{Name: "valid-" + set, Executable: "terraform", Action: proto.CommandGateActionDeny},
		{Name: "regex-" + set, Executable: "kubectl", Regex: "[invalid(\n", Action: proto.CommandGateActionConfirm},
		{Name: "allow-" + set, Executable: "kubectl", Modes: []string{"newer"}, Action: proto.CommandGateActionAllow},
	}
	// A caller without a logger does not use up the report.
	Match(rules, NewRequest("ls", "", "", "", "", proto.ModeBypass, true, nil))

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			<-start
			for _, command := range []string{"ls", "kubectl get", "terraform apply"} {
				Match(rules, NewRequest(command, "", "", "", "", proto.ModeBypass, true, nil).WithInvalidReport(logf))
			}
		})
	}
	close(start)
	wg.Wait()

	if len(reports) != 1 {
		t.Fatalf("got %d reports, want 1: %q", len(reports), reports)
	}
	for _, want := range []string{
		`rules[1] ("regex-` + set + `") asks for every command it might cover: regex compile failed`,
		`rules[2] ("allow-` + set + `") dropped: modes[0] "newer" is not a recognized permission mode`,
	} {
		if !strings.Contains(reports[0], want) {
			t.Errorf("report %q does not contain %q", reports[0], want)
		}
	}
	if strings.Contains(reports[0], "valid-"+set) || strings.Contains(reports[0], "\n") {
		t.Errorf("report names a valid rule or spans lines: %q", reports[0])
	}

	Match(rules[:1], NewRequest("ls", "", "", "", "", proto.ModeBypass, true, nil).WithInvalidReport(logf))
	if len(reports) != 1 {
		t.Fatalf("a valid rule set was reported: %q", reports[1:])
	}
}

// Callers that all miss the cache still share one compiled entry, so the report's once covers them; that includes
// the compile that fills the cache.
func TestConcurrentFirstCompilesShareOneEntry(t *testing.T) {
	t.Parallel()

	const callers = 8
	rules := []proto.CommandGateRule{{Name: "broken", Regex: `[invalid(`, Action: proto.CommandGateActionDeny}}
	for _, cached := range []int{0, maxCompiledRuleCacheEntries - 1, maxCompiledRuleCacheEntries} {
		t.Run(fmt.Sprintf("%d_cached", cached), func(t *testing.T) {
			cache := &commandGateRuleCache{entries: make(map[string]*compiledCommandGateRules)}
			for i := range cached {
				cache.entries[fmt.Sprint(i)] = &compiledCommandGateRules{}
			}
			var missed, done sync.WaitGroup
			missed.Add(callers)
			cache.onMiss = func() {
				missed.Done()
				missed.Wait() // nobody compiles before every caller has missed
			}
			got := make([]*compiledCommandGateRules, callers)
			for i := range got {
				done.Go(func() { got[i] = cache.getOrCompile(rules) })
			}
			done.Wait()
			for i, compiled := range got {
				if compiled != got[0] {
					t.Errorf("caller %d got its own compiled entry", i)
				}
			}
			if again := cache.getOrCompile(rules); again != got[0] {
				t.Error("the invalid rule set was not cached")
			}
		})
	}
}

// Rule text that did not validate reaches the card on one line and within the usual limits.
func TestInvalidRuleTextIsSafeForTheCard(t *testing.T) {
	t.Parallel()

	rule := proto.CommandGateRule{Name: "na\x1bme" + strings.Repeat("n", proto.MaxCommandGateRuleNameBytes),
		Reason:     "first\nsecond" + strings.Repeat("\u00e9", proto.MaxCommandGateRuleReasonBytes),
		Executable: "kubectl", Action: proto.CommandGateActionConfirm}
	verdict, ok := Match([]proto.CommandGateRule{rule}, NewRequest("kubectl get", "", "", "", "", proto.ModeBypass, true, nil))
	if !ok || verdict.Action() != proto.CommandGateActionConfirm || !verdict.Conservative() {
		t.Fatalf("got %+v, %v", verdict, ok)
	}
	shown := verdict.Rule()
	if err := shown.Validate(); err != nil {
		t.Fatalf("the shown rule is still invalid: %v", err)
	}
	if !strings.HasPrefix(shown.Name, "na me") || !strings.HasPrefix(shown.Reason, "first second") {
		t.Fatalf("got name %q, reason %q", shown.Name, shown.Reason)
	}
}
