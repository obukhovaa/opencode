package logging

import (
	"fmt"
	"sync/atomic"
)

// redactor, when set, is applied to every log message, every string, error
// and fmt.Stringer log argument, and every debug session log file write. The
// MCP run-secrets package installs it so a per-run secret that an MCP server
// echoes back (in an error, a stderr line or a response) never reaches a log
// line or the debug output.
var redactor atomic.Pointer[func(string) string]

// SetRedactor installs fn as the log redactor; nil removes it.
func SetRedactor(fn func(string) string) {
	if fn == nil {
		redactor.Store(nil)
		return
	}
	redactor.Store(&fn)
}

// redactString applies the installed redactor to s.
func redactString(s string) string {
	if p := redactor.Load(); p != nil && s != "" {
		return (*p)(s)
	}
	return s
}

// redactLog applies the installed redactor to a log message and to every
// string, error and fmt.Stringer argument, keys included (a key holds no
// secret, so it comes back unchanged). Stringers such as time.Duration are
// passed on as their String() form. Other values (numbers, bools) are left
// as they are: a secret is a string.
func redactLog(msg string, args []any) (string, []any) {
	p := redactor.Load()
	if p == nil {
		return msg, args
	}
	fn := *p
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case string:
			out[i] = fn(v)
		case error, fmt.Stringer:
			// fmt.Sprint: a typed-nil receiver renders "<nil>", as under slog, instead of panicking.
			out[i] = fn(fmt.Sprint(v))
		default:
			out[i] = a
		}
	}
	return fn(msg), out
}
