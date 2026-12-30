// Package docscheck reads parts of the Markdown pages under docs/ so that a
// test can hold the documentation against the code: a section by its
// heading, the rows of a table, the fenced examples of one language.
//
// It is for tests only. It reads Markdown as these pages write it and is no
// general parser: headings start with "#", tables are pipe tables, fences are
// three backticks.
package docscheck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Doc is a page of the documentation, or a section of one.
type Doc struct {
	// Name says where the text comes from, for error messages.
	Name  string
	lines []string
}

// Parse returns text as a Doc.
func Parse(name, text string) *Doc {
	return &Doc{Name: name, lines: strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")}
}

// Page reads docs/<name> of the repository the test runs in, for example
// Page("mcp.md").
func Page(name string) (*Doc, error) {
	root, err := repositoryRoot()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "docs", name))
	if err != nil {
		return nil, err
	}
	return Parse("docs/"+name, string(raw)), nil
}

// repositoryRoot walks up from the working directory to the directory that
// holds go.mod. A test runs in the directory of its package.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above the working directory")
		}
		dir = parent
	}
}

// Text returns the Markdown of the page or section.
func (d *Doc) Text() string {
	return strings.Join(d.lines, "\n")
}

// heading returns the level and the title of a heading line, or level 0.
func heading(line string) (level int, title string) {
	trimmed := strings.TrimLeft(line, "#")
	level = len(line) - len(trimmed)
	if level == 0 || level > 6 || !strings.HasPrefix(trimmed, " ") {
		return 0, ""
	}
	return level, strings.TrimSpace(trimmed)
}

// Section returns the part of the page under the heading with the given
// title, at any level: everything up to the next heading of the same or a
// higher level. Headings inside fenced blocks do not count.
func (d *Doc) Section(title string) (*Doc, error) {
	start, level := -1, 0
	fenced := false
	for i, line := range d.lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		l, t := heading(line)
		if l == 0 {
			continue
		}
		if start < 0 {
			if t == title {
				start, level = i+1, l
			}
			continue
		}
		if l <= level {
			return &Doc{Name: d.Name + " § " + title, lines: d.lines[start:i]}, nil
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("%s has no section %q", d.Name, title)
	}
	return &Doc{Name: d.Name + " § " + title, lines: d.lines[start:]}, nil
}

// Table is a pipe table: its header cells and its rows.
type Table struct {
	Header []string
	Rows   [][]string
}

// Tables returns the pipe tables of the page or section, in order. Cells are
// trimmed; an escaped pipe (\|) inside a cell is kept as a pipe.
func (d *Doc) Tables() []Table {
	var tables []Table
	fenced := false
	for i := 0; i < len(d.lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(d.lines[i]), "```") {
			fenced = !fenced
			continue
		}
		if fenced || i+1 >= len(d.lines) || !isRow(d.lines[i]) || !isDivider(d.lines[i+1]) {
			continue
		}
		table := Table{Header: cells(d.lines[i])}
		i += 2
		for ; i < len(d.lines) && isRow(d.lines[i]); i++ {
			table.Rows = append(table.Rows, cells(d.lines[i]))
		}
		tables = append(tables, table)
		i--
	}
	return tables
}

// Table returns the one table of the page or section.
func (d *Doc) Table() (Table, error) {
	tables := d.Tables()
	if len(tables) != 1 {
		return Table{}, fmt.Errorf("%s has %d tables, want 1", d.Name, len(tables))
	}
	return tables[0], nil
}

// Column returns the cells of the column under the given header.
func (t Table) Column(header string) ([]string, error) {
	for i, h := range t.Header {
		if h != header {
			continue
		}
		column := make([]string, 0, len(t.Rows))
		for _, row := range t.Rows {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			column = append(column, cell)
		}
		return column, nil
	}
	return nil, fmt.Errorf("the table has no column %q (it has %q)", header, t.Header)
}

func isRow(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "|")
}

func isDivider(line string) bool {
	if !isRow(line) {
		return false
	}
	for _, cell := range cells(line) {
		if cell == "" || strings.Trim(cell, "-: ") != "" {
			return false
		}
	}
	return true
}

func cells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	const escaped = "\x00"
	line = strings.ReplaceAll(line, `\|`, escaped)
	parts := strings.Split(line, "|")
	for i, part := range parts {
		parts[i] = strings.TrimSpace(strings.ReplaceAll(part, escaped, "|"))
	}
	return parts
}

// Fenced returns the contents of the fenced blocks whose info string is
// language, in order; "" selects the blocks without one.
func (d *Doc) Fenced(language string) []string {
	var blocks []string
	var block []string
	open, wanted := false, false
	for _, line := range d.lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "```") {
			if open && wanted {
				block = append(block, line)
			}
			continue
		}
		if !open {
			open, wanted, block = true, strings.TrimSpace(strings.TrimPrefix(trimmed, "```")) == language, nil
			continue
		}
		if wanted {
			blocks = append(blocks, strings.Join(block, "\n"))
		}
		open = false
	}
	return blocks
}

// Code returns the text between the first pair of backticks in s, or s
// itself when it has none: the name a table cell or a list item documents.
func Code(s string) string {
	_, rest, ok := strings.Cut(s, "`")
	if !ok {
		return s
	}
	name, _, ok := strings.Cut(rest, "`")
	if !ok {
		return s
	}
	return name
}
