package docscheck

import (
	"reflect"
	"testing"
)

const sample = "# Page\n" +
	"\n" +
	"Intro.\n" +
	"\n" +
	"## First\n" +
	"\n" +
	"| Name | Meaning |\n" +
	"|---|:---|\n" +
	"| `one` | the first, a \\| b |\n" +
	"| `two` | |\n" +
	"\n" +
	"```json\n" +
	"{\"a\": 1}\n" +
	"```\n" +
	"\n" +
	"### Nested\n" +
	"\n" +
	"```\n" +
	"## Not a heading\n" +
	"| not | a table |\n" +
	"|---|---|\n" +
	"```\n" +
	"\n" +
	"## Second\n" +
	"\n" +
	"```json\n" +
	"{\"b\": 2}\n" +
	"```\n"

func TestSection(t *testing.T) {
	page := Parse("sample", sample)
	first, err := page.Section("First")
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Fenced("json"); !reflect.DeepEqual(got, []string{`{"a": 1}`}) {
		t.Errorf("json blocks of First = %q: the section has to end before Second", got)
	}
	if _, err := first.Section("Nested"); err != nil {
		t.Errorf("a section holds its subsections: %v", err)
	}
	if _, err := page.Section("Not a heading"); err == nil {
		t.Error("a heading inside a fenced block was taken for a section")
	}
	if _, err := page.Section("Absent"); err == nil {
		t.Error("a missing section has to be an error")
	}
	second, err := page.Section("Second")
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Fenced("json"); !reflect.DeepEqual(got, []string{`{"b": 2}`}) {
		t.Errorf("json blocks of Second = %q", got)
	}
}

func TestTable(t *testing.T) {
	page := Parse("sample", sample)
	if got := len(page.Tables()); got != 1 {
		t.Fatalf("the page has %d tables, want 1: a table inside a fenced block does not count", got)
	}
	table, err := page.Table()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Name", "Meaning"}; !reflect.DeepEqual(table.Header, want) {
		t.Errorf("header = %q, want %q", table.Header, want)
	}
	names, err := table.Column("Name")
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range names {
		names[i] = Code(name)
	}
	if want := []string{"one", "two"}; !reflect.DeepEqual(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
	meanings, _ := table.Column("Meaning")
	if want := []string{"the first, a | b", ""}; !reflect.DeepEqual(meanings, want) {
		t.Errorf("meanings = %q, want %q", meanings, want)
	}
	if _, err := table.Column("Absent"); err == nil {
		t.Error("a missing column has to be an error")
	}
}

func TestFenced(t *testing.T) {
	page := Parse("sample", sample)
	if got := page.Fenced("json"); len(got) != 2 {
		t.Errorf("json blocks = %q, want two", got)
	}
	if got := page.Fenced(""); len(got) != 1 || got[0] != "## Not a heading\n| not | a table |\n|---|---|" {
		t.Errorf("blocks without a language = %q", got)
	}
	if got := page.Fenced("yaml"); got != nil {
		t.Errorf("yaml blocks = %q, want none", got)
	}
}

func TestCode(t *testing.T) {
	for in, want := range map[string]string{"`name`": "name", "the `name` here": "name", "plain": "plain", "odd ` one": "odd ` one"} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPage(t *testing.T) {
	page, err := Page("mcp.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := page.Section("Configuration"); err != nil {
		t.Error(err)
	}
	if _, err := Page("no-such-page.md"); err == nil {
		t.Error("a missing page has to be an error")
	}
}
