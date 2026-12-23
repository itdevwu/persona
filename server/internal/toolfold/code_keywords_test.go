package toolfold

import "testing"

// TestCodeExecChineseTriggerRecall pins the P0 exposure fix: Chinese aggregation
// wording and English batch/aggregate aliases must rank the code entry first even
// though the description is English single-source.
func TestCodeExecChineseTriggerRecall(t *testing.T) {
	code := NewEntry("code_exec", "code", "Run bounded read-only aggregation scripts over tools.", nil).
		WithKeywords("code_exec", "aggregate", "dedupe", "batch", "聚合", "统计", "汇总", "去重",
			"多关键词", "跨项目", "批量查询")
	other := NewEntry("todo_list", "todo", "List todos.", nil)
	entries := []Entry{other, code}
	for _, q := range []string{"把几个项目的待办聚合统计一下", "跨项目汇总去重", "多关键词批量查询", "aggregate dedupe batch"} {
		got := Search(entries, q, nil, 5)
		if len(got) == 0 || got[0].Name() != "code_exec" {
			t.Fatalf("query %q did not rank code_exec first: %+v", q, got)
		}
	}
}

// TestKeywordEntryKeepsCompactCopy ensures keywords survive compact rendering.
func TestKeywordEntryKeepsCompactCopy(t *testing.T) {
	e := NewEntry("code_exec", "code", "desc", nil).WithKeywords("聚合")
	c := CompactEntry(e)
	if len(c.keywords) != 1 || c.keywords[0] != "聚合" {
		t.Fatalf("compact entry lost keywords: %#v", c.keywords)
	}
}
