package codexmodel

import (
	"strings"
	"testing"
)

const sampleGrokConfig = `# my grok
theme = "dark"

[models]
# picked in /settings
default = "grok-old"   # comment
hidden_models = [
  "a",
  "[ui]",
]

[ui]
yolo = false
note = """
[models]
default = "inside a string"
"""

[[marketplace.sources]]
url = "https://example.com/one"
default = "array entry"

[[marketplace.sources]]
url = "https://example.com/two"
`

// tableValues is what TomlTableEntries reads, by key.
func tableValues(text string) map[string]any {
	out := map[string]any{}
	for _, e := range TomlTableEntries(text) {
		out[e.Key()] = e.Value()
	}
	return out
}

func TestTomlValuesReadsTables(t *testing.T) {
	v := tableValues(sampleGrokConfig)
	if v["theme"] != "dark" || v["models.default"] != "grok-old" || v["ui.yolo"] != false {
		t.Fatalf("%v", v)
	}
	for _, k := range []string{"default", "marketplace.sources.default", "ui.default"} {
		if _, ok := v[k]; ok {
			t.Fatalf("%s is not a key of the file's tables: %v", k, v)
		}
	}
	if got := tableValues("ui.compact_mode = true\n")["ui.compact_mode"]; got != true {
		t.Fatalf("a top-level dotted key reads as its table's: %v", got)
	}
}

func TestTomlSetDottedReplacesInPlace(t *testing.T) {
	got, err := TomlSetDotted(sampleGrokConfig, "models.default", "grok-new")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(sampleGrokConfig, `default = "grok-old"   # comment`, `default = "grok-new"`, 1)
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTomlSetDottedAddsToExistingTable(t *testing.T) {
	got, err := TomlSetDotted(sampleGrokConfig, "ui.permission_mode", "ask")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(sampleGrokConfig, "\"\"\"\n\n[[marketplace", "\"\"\"\npermission_mode = \"ask\"\n\n[[marketplace", 1)
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if v := tableValues(got); v["ui.permission_mode"] != "ask" || v["ui.yolo"] != false {
		t.Fatalf("%v", v)
	}
}

func TestTomlSetDottedCreatesMissingTable(t *testing.T) {
	text := "theme = \"dark\"\n\n[[marketplace.sources]]\nurl = \"x\"\n"
	got, err := TomlSetDotted(text, "ui.compact_mode", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := text + "\n[ui]\ncompact_mode = true\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// A missing file (empty text) gets just the table.
	got, err = TomlSetDotted("", "models.default", "m")
	if err != nil {
		t.Fatal(err)
	}
	if want := "[models]\ndefault = \"m\"\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestTomlSetDottedRemoves(t *testing.T) {
	for _, value := range []any{nil, ""} {
		got, err := TomlSetDotted(sampleGrokConfig, "models.default", value)
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(sampleGrokConfig, "default = \"grok-old\"   # comment\n", "", 1)
		if got != want {
			t.Fatalf("got\n%s", got)
		}
	}
	got, err := TomlSetDotted(sampleGrokConfig, "ui.compact_mode", nil)
	if err != nil || got != sampleGrokConfig {
		t.Fatalf("removing a key that is not there changes nothing: %v\n%s", err, got)
	}
}

func TestTomlQuotedHeaderEndsTheTable(t *testing.T) {
	in := "[ui]\nyolo = true\n\n[projects.\"/home/me/repo\"]\ntrust_level = \"trusted\"\ncompact_mode = true\n"
	v := tableValues(in)
	if _, ok := v["ui.compact_mode"]; ok {
		t.Fatalf("a key under a quoted header is not the previous table's: %v", v)
	}
	if v["ui.yolo"] != true {
		t.Fatalf("%v", v)
	}
	got, err := TomlSetDotted(in, "ui.compact_mode", false)
	if err != nil {
		t.Fatal(err)
	}
	want := "[ui]\nyolo = true\ncompact_mode = false\n\n[projects.\"/home/me/repo\"]\ntrust_level = \"trusted\"\ncompact_mode = true\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if got := tableValues(got)["ui.compact_mode"]; got != false {
		t.Fatalf("read back %v", got)
	}
}

func TestTomlSetDottedKeepsDottedKeyTables(t *testing.T) {
	in := "theme = \"dark\"\nui.yolo = true\nui.note = \"\"\"\nx\n\"\"\"\n\n[models]\ndefault = \"a\"\n"
	got, err := TomlSetDotted(in, "ui.compact_mode", true)
	if err != nil {
		t.Fatal(err)
	}
	want := "theme = \"dark\"\nui.yolo = true\nui.note = \"\"\"\nx\n\"\"\"\nui.compact_mode = true\n\n[models]\ndefault = \"a\"\n"
	if got != want {
		t.Fatalf("a table defined by dotted keys gets a dotted key, not a second [ui]:\ngot\n%s\nwant\n%s", got, want)
	}

	in = "[tui]\nui.yolo = true\n"
	got, err = TomlSetDotted(in, "tui.ui.compact_mode", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := "[tui]\nui.yolo = true\nui.compact_mode = true\n"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTomlSetDottedSubtableMultilineAndEscapedTripleQuotes(t *testing.T) {
	t.Run("child_subtable_does_not_capture_parent_table_key", func(t *testing.T) {
		in := "[ui.theme]\ndark = true\n"
		got, err := TomlSetDotted(in, "ui.compact_mode", true)
		if err != nil {
			t.Fatal(err)
		}
		want := "[ui.theme]\ndark = true\n\n[ui]\ncompact_mode = true\n"
		if got != want {
			t.Fatalf("wrote parent key inside child subtable:\ngot:\n%s\nwant:\n%s", got, want)
		}
		vals := tableValues(got)
		if vals["ui.compact_mode"] != true || vals["ui.theme.dark"] != true {
			t.Fatalf("unexpected values: %v", vals)
		}
		if _, leaked := vals["ui.theme.ui.compact_mode"]; leaked {
			t.Fatalf("leaked bogus nested key: %v", vals)
		}
	})

	t.Run("replace_and_remove_multiline_value", func(t *testing.T) {
		in := "[models]\ndefault = \"\"\"\ngrok-old\n\"\"\"\nfallback = \"keep\"\n"
		replaced, err := TomlSetDotted(in, "models.default", "grok-new")
		if err != nil {
			t.Fatal(err)
		}
		wantReplaced := "[models]\ndefault = \"grok-new\"\nfallback = \"keep\"\n"
		if replaced != wantReplaced {
			t.Fatalf("replace multiline left dangling lines:\ngot:\n%s\nwant:\n%s", replaced, wantReplaced)
		}
		removed, err := TomlSetDotted(in, "models.default", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantRemoved := "[models]\nfallback = \"keep\"\n"
		if removed != wantRemoved {
			t.Fatalf("remove multiline left dangling lines:\ngot:\n%s\nwant:\n%s", removed, wantRemoved)
		}
	})

	t.Run("escaped_triple_quotes_inside_multiline_basic_string", func(t *testing.T) {
		in := "[ui]\nnote = \"\"\"\nescaped \\\"\"\"\n[models]\ndefault = \"spoofed\"\n\"\"\"\n\n[models]\ndefault = \"real\"\n"
		vals := tableValues(in)
		if vals["models.default"] != "real" {
			t.Fatalf("escaped triple quotes broke table scan: %v", vals)
		}
		if _, bogus := vals["ui.note"]; bogus {
			t.Fatalf("multiline string should not parse as empty scalar: %v", vals)
		}
		got, err := TomlSetDotted(in, "models.default", "updated")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "default = \"spoofed\"") || !strings.Contains(got, "[models]\ndefault = \"updated\"\n") {
			t.Fatalf("modified spoofed line inside multiline string:\n%s", got)
		}
	})

	t.Run("escaped_triple_quotes_on_opening_line_and_escaped_backslash_before_close", func(t *testing.T) {
		in := "[ui]\nnote = \"\"\"start \\\"\"\"\n[models]\ndefault = \"spoofed\"\nend \\\\\"\"\"\n\n[models]\ndefault = \"real\"\n"
		got, err := TomlSetDotted(in, "models.default", "updated")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "default = \"spoofed\"") || !strings.Contains(got, "[models]\ndefault = \"updated\"\n") {
			t.Fatalf("opening-line escaped triple quote or escaped backslash close broke edit:\n%s", got)
		}
	})
}

func TestTomlSetDottedTopLevelAndInline(t *testing.T) {
	got, err := TomlSetDotted("model = \"gpt-5\"\n\n[models]\ndefault = \"x\"\n", "model", "gpt-5.5")
	if err != nil || got != TomlSet("model = \"gpt-5\"\n\n[models]\ndefault = \"x\"\n", "model", "gpt-5.5") {
		t.Fatalf("a top-level key goes through tomlSet: %v\n%s", err, got)
	}
	got, err = TomlSetDotted("ui.yolo = true\n", "ui.yolo", false)
	if err != nil || got != "ui.yolo = false\n" {
		t.Fatalf("a top-level dotted key is replaced in place: %v %q", err, got)
	}
	if _, err := TomlSetDotted("ui = { yolo = true }\n", "ui.compact_mode", true); err == nil {
		t.Fatal("an inline table must not get a second [ui]")
	}
}
