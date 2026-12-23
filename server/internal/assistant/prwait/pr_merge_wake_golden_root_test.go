//go:build !assistant_shard || assistant_repo_pr

package prwait_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/prompts"
)

func answerLanguage(locale string) string { return answerlang.Of(locale) }

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("..", "testdata", "prompts", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if got == "" {
			t.Fatal("refusing to replace a golden with an empty render")
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s\n--- got ---\n%s\n--- want ---\n%s", name, path, got, want)
	}
}

func TestGoldenPRMergedWakeLanguages(t *testing.T) {
	const pr1 = "https://github.com/example/app/pull/42"
	const pr2 = "https://github.com/example/app/pull/41"
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		single := prompts.RenderPRMergedWake(prompts.PRMergedWake{
			Language: answerLanguage(locale),
			PRURL:    pr1,
		})
		if !strings.Contains(single, pr1) || !strings.Contains(single, "done_when") || !strings.Contains(single, "task_review(accepted)") {
			t.Fatalf("%s single PR wake lost key guidance: %s", locale, single)
		}
		golden(t, "pr_merged_wake.single."+locale, single)

		multi := prompts.RenderPRMergedWake(prompts.PRMergedWake{
			Language: answerLanguage(locale),
			PRURL:    pr1,
			OtherPRs: []string{pr2},
		})
		if !strings.Contains(multi, pr1) || !strings.Contains(multi, pr2) {
			t.Fatalf("%s multi PR wake lost PR URLs: %s", locale, multi)
		}
		golden(t, "pr_merged_wake.multi."+locale, multi)

		concernSingle := prompts.RenderPRMergedWake(prompts.PRMergedWake{
			Language: answerLanguage(locale),
			PRURL:    pr1,
			Concern:  true,
		})
		if !strings.Contains(concernSingle, pr1) || !strings.Contains(concernSingle, "concern_report") {
			t.Fatalf("%s concern single PR wake lost key guidance: %s", locale, concernSingle)
		}
		for _, forbidden := range []string{"task_review(accepted)", "todo_complete", "done_when"} {
			if strings.Contains(concernSingle, forbidden) {
				t.Fatalf("%s concern PR wake must not mention %q: %s", locale, forbidden, concernSingle)
			}
		}
		golden(t, "pr_merged_wake.concern."+locale, concernSingle)

		concernMulti := prompts.RenderPRMergedWake(prompts.PRMergedWake{
			Language: answerLanguage(locale),
			PRURL:    pr1,
			OtherPRs: []string{pr2},
			Concern:  true,
			Children: []prompts.ParentCloseoutChild{{
				ID: "todo_child_1", Title: "Verify the API", PRs: []string{"https://github.com/example/app/pull/43"},
			}},
		})
		if !strings.Contains(concernMulti, pr1) || !strings.Contains(concernMulti, pr2) || !strings.Contains(concernMulti, "concern_report") {
			t.Fatalf("%s concern multi PR wake lost PR URLs or concern_report: %s", locale, concernMulti)
		}
		golden(t, "pr_merged_wake.concern_multi."+locale, concernMulti)
	}
}
