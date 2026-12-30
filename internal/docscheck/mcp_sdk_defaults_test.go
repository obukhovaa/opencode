package docscheck_test

import (
	"slices"
	"testing"

	"github.com/opencode-ai/opencode/internal/docscheck"
	"github.com/opencode-ai/opencode/internal/llm/agent"
)

// The "SDK defaults" table of docs/mcp.md lists the defaults of the MCP SDK
// that changed with its upgrade: exactly the ones agent.MCPSDKDefaults does
// not mark as pinned, each of which has a case in the agent package's
// TestMCPSDKDefaults.
func TestMCPSDKDefaultsDocumented(t *testing.T) {
	page, err := docscheck.Page("mcp.md")
	if err != nil {
		t.Fatal(err)
	}
	section, err := page.Section("SDK defaults")
	if err != nil {
		t.Fatal(err)
	}
	table, err := section.Table()
	if err != nil {
		t.Fatal(err)
	}
	cells, err := table.Column("Default")
	if err != nil {
		t.Fatal(err)
	}
	var documented []string
	for _, cell := range cells {
		documented = append(documented, docscheck.Code(cell))
	}

	var changed []string
	for _, d := range agent.MCPSDKDefaults() {
		if !d.Pinned {
			changed = append(changed, d.Name)
		}
	}
	for _, name := range changed {
		if !slices.Contains(documented, name) {
			t.Errorf("%s changed with the SDK upgrade and is not in the table", name)
		}
	}
	for i, name := range documented {
		if !slices.Contains(changed, name) {
			t.Errorf("the table lists %s, which is no changed default", name)
		}
		if slices.Index(documented, name) != i {
			t.Errorf("the table lists %s twice", name)
		}
		for _, cell := range table.Rows[i][1:] {
			if cell == "" {
				t.Errorf("the row of %s has an empty cell", name)
			}
		}
	}
}
