// Package runsecrets carries the per-run secrets a pool pod receives in the
// POST /flow body (`runSecrets`, c2-agent change cd-6188-pool-run-secrets)
// and resolves `$NAME` references in MCP server headers from them.
//
// A pool pod boots with no key of any one flow. A flow whose MCP servers need
// a key gets it per run, and the pod uses it for one thing only: to fill in a
// `$NAME` reference in an MCP server header. The values never reach a child
// process environment, a file, the session store or the model:
//
//   - Tool calls take them from the run context (WithSecrets), the way the
//     per-run MCP token rides on mcpauthctx.
//   - Tool discovery is context-free, so the MCP registry keeps the current
//     run's map itself (MCPRegistry.SetDiscoverySecrets) and publishes it here
//     with SetCurrent, which is also what the log redactor reads.
//   - Every value of the map, and every value resolved into a header from
//     opencode's own environment, is replaced with Marker in MCP responses,
//     debug output and log lines (Redact).
//
// The package depends on the standard library and the logging package only,
// so internal/api (the flow runner) and internal/llm/agent (the MCP registry)
// can both import it.
package runsecrets

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/opencode-ai/opencode/internal/logging"
)

const (
	// Marker replaces a redacted value.
	Marker = "[redacted]"
	// MinValueBytes is the shortest value the pod accepts in runSecrets, and
	// the shortest value redacted. A shorter value (a tenant id, a counter) is
	// not a credential, and replacing it would turn every occurrence of, say,
	// `42` in every tool result and log line into Marker.
	MinValueBytes = 8
	// MaxValueBytes is the longest value the pod accepts in runSecrets.
	MaxValueBytes = 8 << 10
	// MaxEncodedBytes caps the JSON encoding of the whole map, measured as
	// json.Marshal writes it (the orchestrator measures the same way).
	MaxEncodedBytes = 16 << 10
)

// namePattern is an environment-variable name: what `$NAME` can reference.
var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidName reports whether name may be a runSecrets key.
func ValidName(name string) bool { return namePattern.MatchString(name) }

type ctxKey struct{}

// WithSecrets returns a context carrying m as the run's secrets. An empty m
// returns ctx unchanged. m is copied.
func WithSecrets(ctx context.Context, m map[string]string) context.Context {
	if len(m) == 0 {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, copyMap(m))
}

// FromContext returns the run's secrets on ctx, or nil. The map must be
// treated as read-only.
func FromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(ctxKey{}).(map[string]string)
	return m
}

func copyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// References returns the distinct names s references as `$NAME`, in order of
// first appearance.
func References(s string) []string {
	var names []string
	seen := map[string]bool{}
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		n := nameAt(s, i+1)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	return names
}

// nameAt returns the longest env-var name starting at s[i:], or "".
func nameAt(s string, i int) string {
	j := i
	for j < len(s) {
		c := s[j]
		if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (j > i && c >= '0' && c <= '9') {
			j++
			continue
		}
		break
	}
	return s[i:j]
}

// Expand resolves every `$NAME` in s: first from secrets (the run's
// runSecrets), then from opencode's own environment (os.LookupEnv, which the
// tool-environment deny list never filters; this is how a per-Job pod, which
// gets the key by envFrom, resolves the literal `$NAME` the entrypoint left in
// the config). A name found in neither stays the literal `$NAME`. resolved
// lists the values that were filled in from the environment, so the caller can
// redact them too.
func Expand(s string, secrets map[string]string) (out string, resolved []string) {
	if strings.IndexByte(s, '$') < 0 {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		n := nameAt(s, i+1)
		if n == "" {
			b.WriteByte('$')
			i++
			continue
		}
		if v, ok := secrets[n]; ok {
			b.WriteString(v)
		} else if v, ok := os.LookupEnv(n); ok {
			b.WriteString(v)
			resolved = append(resolved, v)
		} else {
			b.WriteString("$" + n)
		}
		i += 1 + len(n)
	}
	return b.String(), resolved
}

// process-wide state: the current run's map (published by the MCP registry)
// and the environment values ever resolved into a header. Both feed Redact.
var (
	stateMu  sync.Mutex
	current  map[string]string
	envVals  = map[string]struct{}{}
	replacer atomic.Pointer[strings.Replacer]
)

func init() {
	logging.SetRedactor(func(s string) string { return Redact(context.Background(), s) })
}

// SetCurrent publishes m as the current run's secrets for process-wide
// redaction (log lines, debug output). nil clears it. m is copied.
func SetCurrent(m map[string]string) {
	stateMu.Lock()
	defer stateMu.Unlock()
	current = copyMap(m)
	rebuildLocked()
}

// NoteResolved records environment values that were resolved into an MCP
// header, so they are redacted like a runSecrets value. Values shorter than
// MinValueBytes are ignored.
func NoteResolved(values []string) {
	var add []string
	for _, v := range values {
		if len(v) >= MinValueBytes {
			add = append(add, v)
		}
	}
	if len(add) == 0 {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	changed := false
	for _, v := range add {
		if _, ok := envVals[v]; !ok {
			envVals[v] = struct{}{}
			changed = true
		}
	}
	if changed {
		rebuildLocked()
	}
}

func rebuildLocked() {
	values := make([]string, 0, len(current)+len(envVals))
	for _, v := range current {
		values = append(values, v)
	}
	for v := range envVals {
		values = append(values, v)
	}
	replacer.Store(NewReplacer(values))
}

// Redact replaces every secret value in s with Marker: the values of the run
// secrets on ctx (ctx may be nil), the current run's map and every environment
// value resolved into an MCP header.
func Redact(ctx context.Context, s string) string {
	if s == "" {
		return s
	}
	if own := FromContext(ctx); len(own) > 0 {
		values := make([]string, 0, len(own))
		for _, v := range own {
			values = append(values, v)
		}
		if r := NewReplacer(values); r != nil {
			s = r.Replace(s)
		}
	}
	if r := replacer.Load(); r != nil {
		s = r.Replace(s)
	}
	return s
}

// NewReplacer builds a replacer of values (each at least MinValueBytes long)
// with Marker. Each value is replaced raw and in its JSON-escaped forms
// (json.Marshal output without the outer quotes, with and without HTML
// escaping), longest form first over all of them, so a value that contains
// another is never left partly visible. nil when nothing qualifies.
func NewReplacer(values []string) *strings.Replacer {
	seen := map[string]bool{}
	var forms []string
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			forms = append(forms, f)
		}
	}
	for _, v := range values {
		if len(v) < MinValueBytes {
			continue
		}
		add(v)
		if enc, err := json.Marshal(v); err == nil && len(enc) >= 2 {
			add(string(enc[1 : len(enc)-1]))
		}
		var buf bytes.Buffer
		e := json.NewEncoder(&buf)
		e.SetEscapeHTML(false)
		if err := e.Encode(v); err == nil {
			enc := bytes.TrimRight(buf.Bytes(), "\n")
			if len(enc) >= 2 {
				add(string(enc[1 : len(enc)-1]))
			}
		}
	}
	if len(forms) == 0 {
		return nil
	}
	// strings.Replacer tries the old strings in argument order at each
	// position, so longest first makes the longest form win.
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, Marker)
	}
	return strings.NewReplacer(pairs...)
}

// ValidationError is a refused runSecrets map. It names the field or the key,
// never a value.
type ValidationError struct {
	// Key is "" when the whole field is refused (wrong type, map too large).
	Key    string
	Reason string
}

func (e *ValidationError) Error() string {
	if e.Key == "" {
		return "runSecrets " + e.Reason
	}
	return "runSecrets key " + strconvQuote(e.Key) + " " + e.Reason
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Parse decodes and validates a raw `runSecrets` field. Absent, `null` and
// `{}` give nil. The rules are exactly the orchestrator's: every name matches
// [A-Za-z_][A-Za-z0-9_]*, every value is a JSON string of at least
// MinValueBytes and at most MaxValueBytes, and the map's json.Marshal encoding
// is at most MaxEncodedBytes. Anything else is a *ValidationError.
func Parse(raw json.RawMessage) (map[string]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, &ValidationError{Reason: "must be an object of names to string values"}
	}
	if len(fields) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(fields))
	for _, k := range keys {
		if !ValidName(k) {
			return nil, &ValidationError{Key: k, Reason: "is not an environment variable name ([A-Za-z_][A-Za-z0-9_]*)"}
		}
		var v string
		if err := json.Unmarshal(fields[k], &v); err != nil {
			return nil, &ValidationError{Key: k, Reason: "must have a string value"}
		}
		switch {
		case len(v) < MinValueBytes:
			return nil, &ValidationError{Key: k, Reason: "has a value shorter than 8 bytes"}
		case len(v) > MaxValueBytes:
			return nil, &ValidationError{Key: k, Reason: "has a value over 8192 bytes"}
		}
		out[k] = v
	}
	enc, err := json.Marshal(out)
	if err != nil {
		return nil, &ValidationError{Reason: "cannot be JSON-encoded"}
	}
	if len(enc) > MaxEncodedBytes {
		return nil, &ValidationError{Reason: "JSON-encoded map is over 16384 bytes"}
	}
	return out, nil
}
