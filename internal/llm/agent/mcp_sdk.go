package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/opencode-ai/opencode/internal/config"
)

// This file is the one place that builds mcp-go clients.
//
// mcp-go went from v0.43.2 to v1.10.0 in one step. The releases in between
// taught the SDK the 2026-07-28 revision and changed what a client does when
// it is built with no options. Everything below keeps a client behaving as it
// did on v0.43.2: the same requests in the same order, the same deadlines,
// the same process handling. mcpSDKDefaults names each such default and says
// whether it is pinned here or changed with the upgrade; docs/mcp.md lists
// the changed ones under "SDK defaults", and TestMCPSDKDefaults has a case
// for each. The requests themselves are held by the golden files of
// TestMCPWireGolden.

// mcpHandshakeVersion is the protocol revision every client asks for, with
// the initialize handshake.
const mcpHandshakeVersion = "2025-06-18"

// mcpHandshakeVersions are the revisions a server may answer initialize
// with: the ones mcp-go v0.43.2 knew. Any other answer fails the connect, as
// it did then. The SDK itself would take 2025-11-25, and would start sending
// requests of the 2026-07-28 revision to a server that answered with it.
var mcpHandshakeVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// MCPSDKDefault is one behaviour of the MCP SDK that differs between mcp-go
// v0.43.2 and v1.10.0 and that a server, a user or an API client can notice.
type MCPSDKDefault struct {
	// Name identifies the default: it is the name of its case in
	// TestMCPSDKDefaults and, when the default changed, of its entry under
	// "SDK defaults" in docs/mcp.md.
	Name string
	// Pinned says that OpenCode keeps the behaviour of v0.43.2. A default
	// that is not pinned changed with the upgrade.
	Pinned bool
}

// MCPSDKDefaults returns the audited defaults. The list exists for the tests
// that hold it against the client and against the documentation.
func MCPSDKDefaults() []MCPSDKDefault {
	return slices.Clone(mcpSDKDefaults)
}

var mcpSDKDefaults = []MCPSDKDefault{
	// Handshake and requests.
	{Name: "handshake-revision", Pinned: true},
	{Name: "handshake-accepted-revisions", Pinned: true},
	{Name: "request-ids", Pinned: true},
	{Name: "initialized-notification-params", Pinned: true},
	{Name: "input-round-trips", Pinned: true},
	{Name: "tools-list-repeated-cursor"},
	{Name: "server-requests"},
	// Streamable HTTP and HTTP+SSE.
	{Name: "http-redirects", Pinned: true},
	{Name: "http-response-size", Pinned: true},
	{Name: "http-session-delete-headers", Pinned: true},
	{Name: "http-stream-resumption", Pinned: true},
	{Name: "http-requests-after-404"},
	{Name: "http-error-answers"},
	{Name: "http-notification-204"},
	{Name: "event-stream-parsing"},
	{Name: "sse-response-deadline", Pinned: true},
	{Name: "sse-endpoint-origin"},
	{Name: "sse-endpoint-repeated"},
	// Stdio.
	{Name: "stdio-stderr", Pinned: true},
	{Name: "stdio-server-exit", Pinned: true},
	{Name: "stdio-close", Pinned: true},
	{Name: "stdio-cancellation", Pinned: true},
	// What the client makes of answers.
	{Name: "initialize-typed-members"},
	{Name: "tool-schema-decoding"},
	{Name: "tool-list-typed-members"},
	{Name: "tool-result-decoding"},
	{Name: "error-answer-texts"},
	{Name: "tool-list-redaction", Pinned: true},
	{Name: "resource-link-rendering", Pinned: true},
	{Name: "content-meta-rendering", Pinned: true},
	// Diagnostics.
	{Name: "sdk-log-level", Pinned: true},
	{Name: "sdk-log-wording"},
	// `opencode tools serve`, which is built on the SDK's server.
	{Name: "serve-handshake-revision", Pinned: true},
	{Name: "serve-cancellation", Pinned: true},
	{Name: "serve-duplicate-request-ids"},
	{Name: "serve-requests-of-2026-07-28"},
	{Name: "serve-tool-annotations"},
	{Name: "serve-unsupported-method-texts"},
	{Name: "serve-request-validation"},
	{Name: "serve-tool-call-queue"},
	{Name: "serve-answer-order"},
}

// mcpSDKClient is an SDK client with the pins of this file applied.
type mcpSDKClient struct {
	*client.Client
	pins *mcpWirePins
	// stdio is the server process of a stdio client; nil for a remote one.
	stdio *mcpStdioProcess
}

// Initialize runs the handshake. An answer that names a revision outside
// mcpHandshakeVersions comes back as the error v0.43.2 returned for it.
func (c *mcpSDKClient) Initialize(ctx context.Context, request mcp.InitializeRequest) (*mcp.InitializeResult, error) {
	result, err := c.Client.Initialize(ctx, request)
	if err != nil {
		if refused := c.pins.refused.Load(); refused != nil {
			return nil, *refused
		}
	}
	return result, err
}

func (c *mcpSDKClient) Close() error {
	if c.stdio != nil {
		return c.stdio.close(c.Client)
	}
	return c.Client.Close()
}

// mcpWirePins is what the transports of one client share: the things v0.43.2
// put on the wire differently from v1.10.0, whatever the transport.
type mcpWirePins struct {
	// ids numbers the requests of the connection from 1, as each client's
	// own counter did. The SDK now draws ids from one counter per process.
	ids atomic.Int64
	// refused holds the error for an initialize answer whose revision is
	// not in mcpHandshakeVersions.
	refused atomic.Pointer[mcp.UnsupportedProtocolVersionError]
}

// request returns the request as v0.43.2 would have sent it.
func (p *mcpWirePins) request(request transport.JSONRPCRequest) transport.JSONRPCRequest {
	request.ID = mcp.NewRequestId(p.ids.Add(1))
	return request
}

// notification returns the notification as v0.43.2 would have sent it: with
// an empty params object where the SDK now leaves params out.
func (p *mcpWirePins) notification(notification mcp.JSONRPCNotification) mcp.JSONRPCNotification {
	if notification.Params.Meta == nil && notification.Params.AdditionalFields == nil {
		notification.Params.AdditionalFields = map[string]any{}
	}
	return notification
}

// answer checks the revision of an initialize answer before the SDK client
// sees it. Failing the request here keeps the client from sending
// notifications/initialized, which v0.43.2 did not send to a server whose
// revision it refused.
func (p *mcpWirePins) answer(request transport.JSONRPCRequest, response *transport.JSONRPCResponse, err error) (*transport.JSONRPCResponse, error) {
	if err != nil || response == nil || response.Error != nil || request.Method != string(mcp.MethodInitialize) {
		return response, err
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(response.Result, &result) != nil {
		// The SDK client reports an answer it cannot decode.
		return response, nil
	}
	if !slices.Contains(mcpHandshakeVersions, result.ProtocolVersion) {
		refused := mcp.UnsupportedProtocolVersionError{Version: result.ProtocolVersion}
		p.refused.Store(&refused)
		return nil, refused
	}
	return response, nil
}

// The three transports of the SDK, each with the pins applied to what it
// sends. Embedding the SDK type keeps every other method, so the SDK client
// still finds the interfaces it looks for on a transport.
type (
	mcpHTTPTransport struct {
		*transport.StreamableHTTP
		pins *mcpWirePins
	}
	mcpSSETransport struct {
		*transport.SSE
		pins *mcpWirePins
	}
	mcpStdioTransport struct {
		*transport.Stdio
		pins *mcpWirePins
	}
)

func (t *mcpHTTPTransport) SendRequest(ctx context.Context, request transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	request = t.pins.request(request)
	response, err := t.StreamableHTTP.SendRequest(ctx, request)
	return t.pins.answer(request, response, err)
}

func (t *mcpHTTPTransport) SendNotification(ctx context.Context, notification mcp.JSONRPCNotification) error {
	return t.StreamableHTTP.SendNotification(ctx, t.pins.notification(notification))
}

func (t *mcpSSETransport) SendRequest(ctx context.Context, request transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	request = t.pins.request(request)
	response, err := t.SSE.SendRequest(ctx, request)
	if _, bounded := ctx.Deadline(); bounded && mcpSSEWentByDeadline(response, err) {
		// The context ends the wait, as on v0.43.2. It is done at its
		// deadline, which the SDK has just seen pass.
		<-ctx.Done()
		response, err = nil, ctx.Err()
	}
	return t.pins.answer(request, response, err)
}

// mcpSSEOwnTimeout is how the SDK's HTTP+SSE transport starts the error of
// its own timer.
const mcpSSEOwnTimeout = "timeout waiting for SSE response"

// mcpSSEWentByDeadline reports whether the SDK's HTTP+SSE transport stopped
// waiting for an answer because of the deadline it read off the context,
// instead of waiting for the context to be done as v0.43.2 did.
//
// With mcpNoSDKDeadline the SDK has no deadline of its own left, but under a
// context that has one it still arms a timer for the time that remains. The
// timer fires in the same instant as the context is done, and when it wins
// the caller reads the SDK's error and no longer sees that its own deadline
// ended the call. For a deadline that passed while the request was posted the
// SDK returns the context's error at once. That error is still nil when the
// context is not done yet, and the SDK's client then reads an answer that is
// not there.
func mcpSSEWentByDeadline(response *transport.JSONRPCResponse, err error) bool {
	if err == nil {
		return response == nil
	}
	return strings.HasPrefix(err.Error(), mcpSSEOwnTimeout)
}

func (t *mcpSSETransport) SendNotification(ctx context.Context, notification mcp.JSONRPCNotification) error {
	return t.SSE.SendNotification(ctx, t.pins.notification(notification))
}

func (t *mcpStdioTransport) SendRequest(ctx context.Context, request transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	request = t.pins.request(request)
	response, err := t.Stdio.SendRequest(ctx, request)
	return t.pins.answer(request, response, err)
}

// SendNotification drops notifications/cancelled: v0.43.2 told a stdio
// server nothing about a request its caller gave up on, and the registry
// stops such a server by retiring the client (see mcpRegistry.CallTool).
func (t *mcpStdioTransport) SendNotification(ctx context.Context, notification mcp.JSONRPCNotification) error {
	if notification.Method == string(mcp.MethodNotificationCancelled) {
		return nil
	}
	return t.Stdio.SendNotification(ctx, t.pins.notification(notification))
}

// mcpNoSDKDeadline stands for "no deadline of the SDK's own". Calls are
// bounded by mcpInitTimeout and the per-server call timeout; the HTTP+SSE
// transport would otherwise give up on an answer after 60 seconds. What the
// transport still makes of a caller's deadline is undone in its SendRequest
// (mcpSSEWentByDeadline).
const mcpNoSDKDeadline = time.Duration(math.MaxInt64)

// mcpClientOptions are the options of every SDK client.
func mcpClientOptions() []client.ClientOption {
	return []client.ClientOption{
		// The initialize handshake, and no server/discover probe before it.
		client.WithProtocolVersion(mcpHandshakeVersion),
		// A result that asks for input is returned as it is. The SDK would
		// otherwise send the call again, up to ten times.
		client.WithManualInputRoundTrips(),
	}
}

// newMCPClient builds and starts the transport-level client for server m.
func newMCPClient(lifetime context.Context, name string, m config.MCPServer, headers map[string]string) (MCPClient, *mcpProc, error) {
	pins := &mcpWirePins{}
	c := &mcpSDKClient{pins: pins}
	var proc *mcpProc
	switch m.Type {
	case config.MCPSse:
		t, err := transport.NewSSE(m.URL,
			transport.WithHeaders(headers),
			// The SDK's own client refuses a redirect to another origin.
			transport.WithHTTPClient(&http.Client{}),
			// The SDK would refuse an event of more than 32 MiB.
			transport.WithMaxMessageBytes(0),
			transport.WithResponseTimeout(mcpNoSDKDeadline),
			transport.WithSSELogger(mcpSDKLogger()),
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create SSE transport: %w", err)
		}
		c.Client = client.NewClient(&mcpSSETransport{SSE: t, pins: pins}, mcpClientOptions()...)
	case config.MCPHttp:
		t, err := transport.NewStreamableHTTP(m.URL,
			transport.WithHTTPHeaders(headers),
			transport.WithHTTPBasicClient(&http.Client{Transport: mcpHTTPRoundTripper{}}),
			// The SDK would refuse an answer of more than 32 MiB.
			transport.WithHTTPMaxMessageBytes(0),
			transport.WithHTTPLogger(mcpSDKLogger()),
		)
		if err != nil {
			// The wording is the SDK's, which said "SSE" for both.
			return nil, nil, fmt.Errorf("failed to create SSE transport: %w", err)
		}
		c.Client = client.NewClient(&mcpHTTPTransport{StreamableHTTP: t, pins: pins}, mcpClientOptions()...)
	default:
		if m.Command == "" {
			return nil, nil, fmt.Errorf("MCP server %q has no command", name)
		}
		proc = &mcpProc{}
		t, stdio, err := startMCPStdioServer(proc, name, m, mcpDiagnosticsFromContext(lifetime, name))
		if err != nil {
			return nil, nil, fmt.Errorf("failed to start stdio transport: %w", err)
		}
		c.stdio = stdio
		c.Client = client.NewClient(&mcpStdioTransport{Stdio: t, pins: pins}, mcpClientOptions()...)
	}
	if err := c.Start(lifetime); err != nil {
		// Hand the client back for closing: SSE's Start can fail after its
		// reader goroutine runs, and dropping it would leave nothing to close
		// the transport with.
		return c, proc, err
	}
	return c, proc, nil
}

// mcpHTTPRoundTripper sends the requests of the streamable HTTP transport
// and takes back two things the SDK started to do on its own.
type mcpHTTPRoundTripper struct{}

func (mcpHTTPRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case req.Method == http.MethodGet && req.Header.Get("Last-Event-ID") != "":
		// The SDK reopens an answer stream that the server ended early. No
		// GET went out on v0.43.2; such a call failed.
		return nil, errMCPStreamResume
	case req.Method == http.MethodDelete:
		// The request that ends a session carried the session id and the
		// revision and none of the configured headers. The SDK now adds
		// them, Authorization included.
		pinned := req.Clone(req.Context())
		pinned.Header = http.Header{}
		for _, name := range []string{transport.HeaderKeySessionID, transport.HeaderKeyProtocolVersion} {
			if values := req.Header.Values(name); len(values) > 0 {
				pinned.Header[name] = values
			}
		}
		req = pinned
	}
	return http.DefaultTransport.RoundTrip(req)
}

var errMCPStreamResume = fmt.Errorf("the server ended the answer stream early, and reopening it is not enabled")

// mcpStdioProcess is the server process of a stdio client.
//
// The SDK can start the process itself, but then it also decides how the
// process ends: it signals it on Close, and it fails every running and later
// request as soon as the server's stdout ends. v0.43.2 did neither. Close
// closed stdin and waited, which closeMCPClient escalates with signals to the
// process group; a call running when the server died kept waiting for its
// deadline; and a call made afterwards was written to the dead pipe, failed
// with a broken pipe and so proved that it never ran (mcpRequestNotSent).
// OpenCode therefore starts the process and gives the SDK its pipes.
type mcpStdioProcess struct {
	cmd *exec.Cmd
	// released is closed when the client closes. Until then the end of the
	// server's stdout is kept from the SDK.
	released chan struct{}
	once     sync.Once
	err      error
}

// startMCPStdioServer starts server m and returns an SDK transport on its
// pipes. The error texts are the SDK's.
func startMCPStdioServer(proc *mcpProc, name string, m config.MCPServer, policy *mcpDiagnostics) (*transport.Stdio, *mcpStdioProcess, error) {
	// The command func is the only way to keep the process handle, which
	// closeMCPClient needs to stop a server that ignores stdin EOF.
	cmd, err := proc.command(context.Background(), m.Command, m.Env, m.Args)
	if err != nil {
		return nil, nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("failed to start command: %w", err)
	}
	// Read stderr into the debug log. Nothing else reads the pipe: the SDK
	// drains stderr only for a process it started, and a long-lived server
	// that logs would block once the pipe buffer filled.
	go drainMCPStderrReader(stderr, name, policy)

	stdio := &mcpStdioProcess{cmd: cmd, released: make(chan struct{})}
	t := transport.NewIO(&mcpStdoutHold{r: stdout, released: stdio.released}, stdin, stderr)
	// NewIO takes no options; this one only sets the logger.
	transport.WithCommandLogger(mcpSDKLogger())(t)
	// Started under no context, as the SDK started the transport it built
	// for a command.
	if err := t.Start(context.Background()); err != nil {
		_ = cmd.Process.Kill()
		_ = stdio.close(t)
		return nil, nil, err
	}
	return t, stdio, nil
}

// close closes the client and then waits for the process, as the SDK's
// Close did on v0.43.2: with no bound and no signal of its own.
func (s *mcpStdioProcess) close(c interface{ Close() error }) error {
	s.once.Do(func() {
		close(s.released)
		// Closes stdin, which a cooperative server exits on, and stderr.
		closeErr := c.Close()
		waitErr := s.cmd.Wait()
		if closeErr != nil {
			s.err = closeErr
			return
		}
		s.err = waitErr
	})
	return s.err
}

// mcpStdoutHold passes a stdio server's stdout to the SDK and holds back the
// end of the stream until the client is closed.
type mcpStdoutHold struct {
	r        io.Reader
	released <-chan struct{}
}

func (h *mcpStdoutHold) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 || err == nil {
		// Bytes first; an error that came with them comes again.
		return n, nil
	}
	<-h.released
	return 0, err
}

// mcpSDKLogger returns the logger the SDK transports report through.
//
// v0.43.2 printed its diagnostics with the standard log package, which slog
// passes to the default handler as records of level info with "INFO: " or
// "ERROR: " in front of the text. The SDK now logs through slog at the level
// of each message, which would put new error records into a log that is
// watched for errors. The level and the prefix are kept; the wording and the
// fields are the SDK's.
func mcpSDKLogger() *slog.Logger {
	return slog.New(mcpSDKLogHandler{})
}

type mcpSDKLogHandler struct {
	attrs []slog.Attr
}

func (h mcpSDKLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	// v0.43.2 had no diagnostics below info.
	return level >= slog.LevelInfo && slog.Default().Enabled(ctx, slog.LevelInfo)
}

func (h mcpSDKLogHandler) Handle(ctx context.Context, record slog.Record) error {
	prefix := "INFO: "
	if record.Level >= slog.LevelError {
		prefix = "ERROR: "
	}
	out := slog.NewRecord(record.Time, slog.LevelInfo, prefix+record.Message, record.PC)
	out.AddAttrs(h.attrs...)
	record.Attrs(func(attr slog.Attr) bool {
		out.AddAttrs(attr)
		return true
	})
	return slog.Default().Handler().Handle(ctx, out)
}

func (h mcpSDKLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return mcpSDKLogHandler{attrs: append(slices.Clone(h.attrs), attrs...)}
}

// WithGroup keeps the handler flat: the SDK opens no groups.
func (h mcpSDKLogHandler) WithGroup(string) slog.Handler {
	return h
}
