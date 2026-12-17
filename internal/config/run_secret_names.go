package config

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/opencode-ai/opencode/internal/logging"
)

// A `$NAME` reference is resolved only in an MCP server's `headers` (from the
// run's runSecrets, then from opencode's environment; see docs/mcp.md).
// Anywhere else it stays the literal string, so a run-secret name the config
// renderer wrote outside headers silently does nothing. The names a run
// carries are known only per run (POST /flow runSecrets), not at load, so the
// load warns on every `$NAME`-shaped reference outside mcpServers.*.headers.
// The warning names the key path only, never the value.

var (
	secretNameWarningsMu sync.Mutex
	secretNameWarnings   []string
)

// collectSecretNameRefs records the key path of every string under value
// (a parsed config file, before ${VAR} expansion) that holds a `$NAME`
// reference outside mcpServers.*.headers, one entry per reference.
func collectSecretNameRefs(values map[string]any) {
	paths := secretNameRefPaths(values)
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
		logging.Warn("a $NAME reference outside MCP server headers is never resolved and stays a literal string", "path", p)
	}
}

func secretNameRefPaths(values map[string]any) []string {
	var paths []string
	walkSecretNameRefs(values, nil, &paths)
	return paths
}

func walkSecretNameRefs(value any, path []string, out *[]string) {
	switch v := value.(type) {
	case string:
		for n := countNameRefs(v); n > 0; n-- {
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
			walkSecretNameRefs(v[k], append(path[:len(path):len(path)], k), out)
		}
	case []any:
		for i, child := range v {
			walkSecretNameRefs(child, append(path[:len(path):len(path)], fmt.Sprintf("[%d]", i)), out)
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

// countNameRefs counts the `$NAME` references in s, with NAME matching
// [A-Za-z_][A-Za-z0-9_]*, the pattern runsecrets resolves in MCP headers.
// `${NAME}` (config-load expansion) and `$$` do not count.
func countNameRefs(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			continue
		}
		if c := s[i+1]; c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			n++
		}
	}
	return n
}
