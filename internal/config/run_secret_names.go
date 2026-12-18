package config

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/opencode-ai/opencode/internal/logging"
)

// A `$NAME` reference resolves only in MCP server headers (see docs/mcp.md).
// Config loading warns when a name listed in AGENT_MCP_HEADER_ENV appears
// elsewhere. The warning includes the key path and omits the value.
//
// mcpHeaderEnvVar accepts comma- or newline-separated environment variable
// names. The parser drops whitespace and skips invalid names.
const mcpHeaderEnvVar = "AGENT_MCP_HEADER_ENV"

func listedHeaderNames() map[string]bool {
	raw := strings.ReplaceAll(os.Getenv(mcpHeaderEnvVar), "\n", ",")
	var names map[string]bool
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.Join(strings.Fields(entry), "")
		if !validEnvName(entry) {
			continue
		}
		if names == nil {
			names = map[string]bool{}
		}
		names[entry] = true
	}
	return names
}

var (
	secretNameWarningsMu sync.Mutex
	secretNameWarnings   []string
)

// collectSecretNameRefs records the key path of every string under values
// (a parsed config file, before ${VAR} expansion) that references a listed
// name as `$NAME` outside mcpServers.*.headers, one entry per reference.
func collectSecretNameRefs(values map[string]any) {
	listed := listedHeaderNames()
	if len(listed) == 0 {
		return
	}
	paths := secretNameRefPaths(values, listed)
	if len(paths) == 0 {
		return
	}
	secretNameWarningsMu.Lock()
	secretNameWarnings = append(secretNameWarnings, paths...)
	secretNameWarningsMu.Unlock()
}

func resetSecretNameWarnings() {
	secretNameWarningsMu.Lock()
	secretNameWarnings = nil
	secretNameWarningsMu.Unlock()
}

// flushSecretNameWarnings logs one warning per recorded reference. Load calls
// it once the logger is configured.
func flushSecretNameWarnings() {
	secretNameWarningsMu.Lock()
	paths := secretNameWarnings
	secretNameWarnings = nil
	secretNameWarningsMu.Unlock()
	for _, p := range paths {
		logging.Warn("a name listed in AGENT_MCP_HEADER_ENV is used outside MCP server headers, where it is never resolved and stays a literal string", "path", p)
	}
}

func secretNameRefPaths(values map[string]any, listed map[string]bool) []string {
	var paths []string
	walkSecretNameRefs(values, nil, listed, &paths)
	return paths
}

func walkSecretNameRefs(value any, path []string, listed map[string]bool, out *[]string) {
	switch v := value.(type) {
	case string:
		for n := countNameRefs(v, listed); n > 0; n-- {
			*out = append(*out, joinConfigPath(path))
		}
	case map[string]any:
		if isMCPHeadersPath(path) {
			return
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			walkSecretNameRefs(v[k], append(path[:len(path):len(path)], k), listed, out)
		}
	case []any:
		for i, child := range v {
			walkSecretNameRefs(child, append(path[:len(path):len(path)], fmt.Sprintf("[%d]", i)), listed, out)
		}
	}
}

// isMCPHeadersPath reports whether path is mcpServers.<name>.headers.
func isMCPHeadersPath(path []string) bool {
	return len(path) == 3 && strings.EqualFold(path[0], "mcpServers") && strings.EqualFold(path[2], "headers")
}

func joinConfigPath(path []string) string {
	var b strings.Builder
	for _, p := range path {
		if b.Len() > 0 && !strings.HasPrefix(p, "[") {
			b.WriteByte('.')
		}
		b.WriteString(p)
	}
	return b.String()
}

// countNameRefs counts the `$NAME` references in s whose NAME is listed. NAME
// is the longest run of [A-Za-z_][A-Za-z0-9_]* after the `$`, as in
// runsecrets, so `$KEYX` is not a reference to KEY.
// `${NAME}` (config-load expansion) does not count.
func countNameRefs(s string, listed map[string]bool) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		j := i + 1
		for j < len(s) {
			c := s[j]
			if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (j > i+1 && c >= '0' && c <= '9') {
				j++
				continue
			}
			break
		}
		if j > i+1 && listed[s[i+1:j]] {
			n++
		}
		i = j - 1
	}
	return n
}
