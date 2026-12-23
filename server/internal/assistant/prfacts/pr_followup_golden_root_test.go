//go:build !assistant_shard || assistant_repo_pr

package prfacts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	fupPR   = "https://github.com/o/r/pull/77"
	fupTodo = "todo_followup_case"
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

func TestGoldenPRFollowupLanguages(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		for _, event := range []string{"merged", "closed", "conflict", "changes_requested"} {
			text := prompts.RenderPRFollowupNotice(prompts.PRFollowupNotice{
				ID: fupTodo, Title: "Task 原文", PRURL: fupPR, Event: event,
				Language: answerLanguage(locale),
			})
			if !strings.Contains(text, "Task 原文") || !strings.Contains(text, fupPR) {
				t.Fatalf("%s/%s lost the source title or PR URL: %s", locale, event, text)
			}
			golden(t, "pr_followup."+event+"."+locale, text)
		}
	}
}
