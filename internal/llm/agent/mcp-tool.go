package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/agent/mcpauthctx"
	"github.com/opencode-ai/opencode/internal/llm/agent/runsecrets"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"

	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

type (
	MCPServerEventType string

	MCPServerEvent struct {
		Type       MCPServerEventType
		ServerName string
		ToolCount  int
		Error      error
	}
)

const (
	MCPServerToolsLoaded MCPServerEventType = "tools_loaded"
	MCPServerError       MCPServerEventType = "error"
)

type (
	MCPClient interface {
		Initialize(
			ctx context.Context,
			request mcp.InitializeRequest,
		) (*mcp.InitializeResult, error)
		ListTools(ctx context.Context, request mcp.ListToolsRequest) (*mcp.ListToolsResult, error)
		CallTool(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error)
		Close() error
	}

	MCPRegistry interface {
		// LoadTools returns tools matching filter, if registry is not loaded it will
		// begin loading. Load lifetime is owned by the registry (bounded per server by
		// mcpInitTimeout), never by a caller: results land in a cache shared across
		// every agent, and the returned channel always closes within that bound.
		LoadTools(filter *MCPRegistryFiler) <-chan tools.BaseTool
		// CallTool runs tool on MCP server name with JSON-encoded input on a
		// pooled client (see mcp_pool.go) and renders the result for the
		// model. Failures come back as tool error responses.
		CallTool(ctx context.Context, name, tool, input string) tools.ToolResponse
		// Shutdown closes every pooled MCP client, waiting for the closes until
		// ctx is done. Later calls fail fast.
		Shutdown(ctx context.Context)
		// SetDiscoveryAuth records Authorization overrides that registry-owned
		// DISCOVERY fetches apply, keyed by MCP server name (value is the full
		// header, e.g. "Bearer <jwt>"). Passing nil or an empty map clears them.
		//
		// Tool CALLS get their override from the caller's context
		// (mcpauthctx) — per-call, per-run, no shared state. Discovery cannot
		// work that way: it is deliberately context-free (NewToolSet /
		// getTools run under the registry's own lifetime so a short-lived
		// creator can't strand an agent without MCP tools), so the run's
		// token has no context to ride in on. Without this seam a pool pod
		// never authenticates `initialize`/`tools/list`, the server returns
		// 401, and its tools are absent for the whole run — the per-call
		// override then has no tool to apply to.
		SetDiscoveryAuth(overrides map[string]string)
		// SetDiscoverySecrets replaces the run secrets (POST /flow
		// `runSecrets`) that registry-owned DISCOVERY fetches resolve `$NAME`
		// in MCP server headers from, owned by runID. nil or an empty map
		// stores none: every accepted run start calls it, so a run never
		// inherits the previous run's secrets. Under one lock it drops the
		// cached toolset, and closes the pooled clients, of every server whose
		// headers reference a name in the previous map or the new one, and
		// moves the discovery generation on when either map is non-empty, so
		// a fetch started under the old map is never cached or joined.
		SetDiscoverySecrets(runID string, secrets map[string]string)
		// ClearDiscoverySecrets clears the run secrets, with the same drops,
		// only while runID still owns them; otherwise it does nothing (a
		// newer run's SetDiscoverySecrets already replaced them).
		ClearDiscoverySecrets(runID string)
		// LoadedServers returns the set of MCP server names that have successfully loaded tools.
		LoadedServers() map[string]bool
		// ServerTools returns the tool names for a loaded MCP server (without the server prefix).
		ServerTools(name string) []string
		pubsub.Suscriber[MCPServerEvent]
	}
	MCPRegistryFiler struct {
		ToolNames   []string
		ServerNames []string
	}
	mcpRegistry struct {
		// *mcp.ListToolsResult by MCP server name
		mcpTools sync.Map

		// baseCtx owns the lifetime of cache fetches (see getTools). Fetch
		// results are shared singleflight-style across every agent, so a
		// fetch must never run under one caller's request-scoped context —
		// that caller being canceled would poison the entry for every
		// concurrent and future waiter. Normally the app root context.
		baseCtx context.Context

		// Auth and header values must be published and read together under secretsMu.
		discoveryAuth map[string]string

		// secrets is the current run's runSecrets (SetDiscoverySecrets),
		// owned by secretsOwner. secretsGen is the discovery generation: it
		// moves whenever a non-empty map is replaced or cleared, and a
		// discovery fetch is cached or joined only while the generation it
		// started under is still current. Guarded by secretsMu.
		secretsMu    sync.RWMutex
		secrets      map[string]string
		secretsOwner string
		secretsGen   atomic.Uint64

		// pool holds the connected clients that tool calls and discovery
		// fetches share.
		pool *mcpClientPool

		permissions   permission.Service
		agentRegistry agentregistry.Registry
		*pubsub.Broker[MCPServerEvent]
	}

	mcpTool struct {
		mcpName     string
		tool        mcp.Tool
		permissions permission.Service
		reg         agentregistry.Registry
		mcpReg      MCPRegistry
	}
)

// NewMCPRegistry creates the shared MCP registry. ctx bounds the lifetime of
// every cache fetch the registry performs (app shutdown stops in-flight
// loads); it must be a long-lived context, not a request-scoped one.
func NewMCPRegistry(ctx context.Context, permissions permission.Service, agentRegistry agentregistry.Registry) MCPRegistry {
	if ctx == nil {
		ctx = context.Background()
	}
	return &mcpRegistry{
		mcpTools:      sync.Map{},
		baseCtx:       ctx,
		pool:          newMCPClientPool(ctx),
		permissions:   permissions,
		agentRegistry: agentRegistry,
		Broker:        pubsub.NewBroker[MCPServerEvent](),
	}
}

// CallTool runs one tool call on a pooled client. A call whose request
// provably never reached the server — the server dropped the session, or a
// stdio server had already exited — is sent once more on a fresh client.
func (r *mcpRegistry) CallTool(ctx context.Context, name, toolName, input string) tools.ToolResponse {
	m, ok := config.ResolveMCPServers()[name]
	if !ok {
		return tools.NewTextErrorResponse(fmt.Sprintf("no mcp found with name %s", name))
	}
	callTimeout := resolveCallToolTimeout(m)
	maxOutputBytes := resolveCallToolMaxOutputBytes(m)
	for attempt := 1; ; attempt++ {
		conn, err := r.pool.acquire(ctx, name, m)
		if err != nil {
			return redactToolResponse(ctx, mcpConnectErrorResponse(ctx, toolName, err))
		}
		resp, callErr := callMCPTool(ctx, conn.client, toolName, input, callTimeout, maxOutputBytes)
		// A stdio client is also evicted when the caller gave up mid-call, or
		// when the call ran out its own per-call timeout: the server is sent
		// no notifications/cancelled (mcpStdioTransport drops the one the SDK
		// would send), so it would keep working on the abandoned request and
		// every later call on the pooled client would queue behind it.
		// Retiring the client stops the process once its other calls finish,
		// as closing the per-call client used to.
		abandoned := callErr != nil && (ctx.Err() != nil || errors.Is(callErr, errMCPCallTimeout))
		evict := mcpConnBroken(ctx, callErr, conn.remote) || (abandoned && conn.stdio)
		if abandoned && conn.stdio && ctx.Err() == nil {
			logging.Warn("MCP stdio call timed out; retiring the client so later calls get a fresh process",
				"server", name, "tool", toolName, "timeout", callTimeout)
		}
		r.pool.release(conn, evict)
		if attempt == 1 && ctx.Err() == nil && mcpRequestNotSent(callErr) {
			if hidden, _ := ctx.Value(compositionChildKey{}).(bool); hidden || conn.diagnostics.restricted.Load() {
				logging.Info("MCP client lost its session or process; retrying on a fresh client", "server", name, "tool", toolName)
			} else {
				logging.Info("MCP client lost its session or process; retrying on a fresh client", "server", name, "tool", toolName, "cause", callErr)
			}
			continue
		}
		return redactToolResponse(ctx, resp)
	}
}

// redactToolResponse replaces every run-secret value in a tool response's
// text with the redaction marker: the run's own runSecrets, the
// current discovery map and every environment value resolved into an MCP
// header. callMCPTool already redacted the output before it could spill to a
// file; this covers the error texts built around it.
func redactToolResponse(ctx context.Context, resp tools.ToolResponse) tools.ToolResponse {
	resp.Content = runsecrets.Redact(ctx, resp.Content)
	return resp
}

// Shutdown closes every pooled client; see MCPRegistry.
func (r *mcpRegistry) Shutdown(ctx context.Context) {
	r.pool.shutdown(ctx)
}

// mcpConnectErrorResponse renders a failure to get a connected client. A
// handshake that ran out its budget is named as such, but only while the
// caller's own context is alive: otherwise the deadline came from upstream
// and naming mcpInitTimeout would mislead.
func mcpConnectErrorResponse(ctx context.Context, toolName string, err error) tools.ToolResponse {
	if ctx.Err() == nil && errors.Is(err, errMCPHandshakeTimeout) {
		return tools.NewTextErrorResponse(fmt.Sprintf(
			"MCP handshake for tool %q did not complete within %s — the server started but never answered initialize. The agent should try a different approach or skip this step.",
			toolName, mcpInitTimeout,
		))
	}
	return tools.NewTextErrorResponse(err.Error())
}

// resolveMCPHeaders returns the header map to construct an MCP client
// with: the server's static config headers, with a context-scoped
// Authorization override (mcpauthctx.WithAuthOverride, stamped per flow
// run by the flow runner) layered on top when present. The static map
// is returned untouched when no override applies; when one does, a
// fresh copy is built so the shared config map is never mutated —
// concurrent tool calls under different run contexts each see their own
// Authorization value.
//
// The copy drops every pre-existing key that canonicalises to
// Authorization before setting the override. That is not defensive
// tidying: viper lower-cases map keys when loading .opencode.json, so a
// config declaring "Authorization" arrives as "authorization". Setting
// the override under the canonical spelling alongside it would leave the
// map holding two keys that both target the same HTTP header, and the
// mcp-go transport applies headers with `for k, v := range headers {
// req.Header.Set(k, v) }` — so which token actually went out would be
// decided by Go's randomised map iteration order, producing intermittent
// 401s that succeed on retry.
func resolveMCPHeaders(ctx context.Context, name string, static map[string]string) map[string]string {
	override, ok := mcpauthctx.AuthOverrideFromContext(ctx, name)
	if !ok {
		return static
	}
	return layerAuthorization(static, override)
}

// resolvePeerHeader layers the bridge peer id of the calling turn
// (tools.PeerFromContext) under the server's configured peerHeader. No
// header name, or no peer on ctx, returns headers untouched; otherwise a
// fresh copy is built, for the same reasons resolveMCPHeaders gives — and
// any static value under that name is replaced, so a config can never
// pin a peer the bridge did not resolve.
func resolvePeerHeader(ctx context.Context, header string, headers map[string]string) map[string]string {
	if header == "" {
		return headers
	}
	peer, ok := tools.PeerFromContext(ctx)
	if !ok {
		return headers
	}
	if !validHeaderValue(peer.PeerID) {
		// The inbound API only requires a non-empty peer id, and net/http
		// refuses to send a header value holding control characters, which
		// would fail every call of the turn. Send the server no peer instead,
		// dropping any static value too: it would stand in for the peer the
		// bridge did resolve.
		logging.Warn("MCP peer header omitted: peer id is not a valid header value",
			"header", header, "channel", peer.Channel, "identity", peer.Identity, "peer_id", peer.PeerID)
		return withoutHeader(headers, header)
	}
	return layerHeader(headers, header, peer.PeerID)
}

// resolvePeerAuthorHeader layers the author of the calling turn's inbound
// message (tools.PeerAuthorFromContext) under the server's configured
// peerAuthorHeader. Unlike the peer header, a static value under that name
// is dropped even when the turn has no author: a server reads the header as
// "this person wrote the message", so configuration must never supply one.
func resolvePeerAuthorHeader(ctx context.Context, header string, headers map[string]string) map[string]string {
	if header == "" {
		return headers
	}
	author := tools.PeerAuthorFromContext(ctx)
	if author == "" {
		return withoutHeader(headers, header)
	}
	if !validHeaderValue(author) {
		logging.Warn("MCP peer author header omitted: author id is not a valid header value", "header", header)
		return withoutHeader(headers, header)
	}
	return layerHeader(headers, header, author)
}

// resolveFlowArgHeaders layers the job args of the calling turn
// (tools.JobArgsFromContext) under the server's flowArgHeaders (header name ->
// top-level arg name). Every mapped header is first stripped from headers in
// any letter case, whether or not the arg has a usable value, so a static
// config value never stands in for a missing arg. An absent, empty, non-scalar
// or control-character value omits the header; the warning names the header
// only, never the arg or its value. A fresh copy is always built when
// something is mapped.
func resolveFlowArgHeaders(ctx context.Context, mapping, headers map[string]string) map[string]string {
	if len(mapping) == 0 {
		return headers
	}
	out := headers
	names := make([]string, 0, len(mapping))
	for header := range mapping {
		out = withoutHeader(out, header)
		names = append(names, header)
	}
	args, ok := tools.JobArgsFromContext(ctx)
	if !ok {
		return out
	}
	sort.Strings(names)
	for _, header := range names {
		value, ok := flowArgHeaderValue(args[mapping[header]])
		if !ok {
			logging.Warn("MCP flow-arg header omitted: the job arg is absent or not a usable header value", "header", header)
			continue
		}
		out[header] = value
	}
	return out
}

// flowArgHeaderValue renders a job arg as a header value: a non-empty string
// without control characters, or a JSON number (integers without an exponent).
func flowArgHeaderValue(v any) (string, bool) {
	var s string
	switch n := v.(type) {
	case string:
		s = n
	case json.Number:
		s = n.String()
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return "", false
		}
		s = strconv.FormatFloat(n, 'f', -1, 64)
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", false
		}
		s = strconv.FormatFloat(f, 'f', -1, 32)
	case int:
		s = strconv.FormatInt(int64(n), 10)
	case int32:
		s = strconv.FormatInt(int64(n), 10)
	case int64:
		s = strconv.FormatInt(n, 10)
	case uint:
		s = strconv.FormatUint(uint64(n), 10)
	case uint32:
		s = strconv.FormatUint(uint64(n), 10)
	case uint64:
		s = strconv.FormatUint(n, 10)
	default:
		return "", false
	}
	if s == "" || !validHeaderValue(s) {
		return "", false
	}
	return s, true
}

// validHeaderValue reports whether net/http will send v as a header value
// (httpguts.ValidHeaderFieldValue): no control characters but horizontal tab.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if b := v[i]; b == 0x7f || (b < ' ' && b != '\t') {
			return false
		}
	}
	return true
}

// authorizationHeader is the canonical spelling the override is written
// under. net/http canonicalises on Set, but the map itself must hold
// exactly one Authorization-equivalent key — see resolveMCPHeaders.
const authorizationHeader = "Authorization"

// layerAuthorization copies static and replaces any Authorization header
// (in any letter case) with value.
func layerAuthorization(static map[string]string, value string) map[string]string {
	return layerHeader(static, authorizationHeader, value)
}

// layerHeader copies static and replaces any header equal to name in any
// letter case with value, written under name's own spelling.
func layerHeader(static map[string]string, name, value string) map[string]string {
	layered := withoutHeader(static, name)
	layered[name] = value
	return layered
}

// withoutHeader copies static without any header equal to name in any
// letter case.
func withoutHeader(static map[string]string, name string) map[string]string {
	kept := make(map[string]string, len(static)+1)
	for k, v := range static {
		if !strings.EqualFold(k, name) {
			kept[k] = v
		}
	}
	return kept
}

// SetDiscoveryAuth records the Authorization overrides applied to
// registry-owned discovery fetches. See the interface doc for why
// discovery cannot take these from a context.
func (r *mcpRegistry) SetDiscoveryAuth(overrides map[string]string) {
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	r.setDiscoveryAuthLocked(overrides)
}

func (r *mcpRegistry) setDiscoveryAuthLocked(overrides map[string]string) {
	next := make(map[string]string, len(overrides))
	for k, v := range overrides {
		if k != "" && v != "" {
			next[k] = v
		}
	}
	if maps.Equal(next, r.discoveryAuth) {
		return
	}
	r.secretsGen.Add(1)
	for server, old := range r.discoveryAuth {
		if old != next[server] {
			r.mcpTools.Delete(server)
			r.pool.retireServer(server)
		}
	}
	for server := range next {
		if _, existed := r.discoveryAuth[server]; !existed {
			r.mcpTools.Delete(server)
			r.pool.retireServer(server)
		}
	}
	r.discoveryAuth = next
}

// SetDiscoveryIdentity publishes the complete run identity in one transition.
// A discovery must never combine one run's override with another run's headers.
func (r *mcpRegistry) SetDiscoveryIdentity(runID string, secrets, overrides map[string]string) {
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	r.setDiscoveryAuthLocked(overrides)
	r.setDiscoverySecretsLocked(runID, secrets)
}

// ClearDiscoveryIdentity drops the owner's overrides and secrets together.
func (r *mcpRegistry) ClearDiscoveryIdentity(runID string) {
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	if r.secretsOwner == runID {
		r.setDiscoveryAuthLocked(nil)
		r.setDiscoverySecretsLocked("", nil)
	}
}

// discoveryCtx returns baseCtx carrying the recorded discovery auth
// overrides, so the pool's existing mcpauthctx lookup finds them.
// Values only — the lifetime stays baseCtx's, which is the invariant
// TestMCPRegistry_LoadToolsRegistryOwnedLifetime and
// TestMCPRegistry_ShutdownBoundsFetch pin.
func (r *mcpRegistry) discoveryCtx() context.Context {
	ctx, _ := r.discoveryState()
	return ctx
}

// A discovery may reach the pool after the credentials it captured have
// been retired. Check its generation under the pool lock without acquiring
// secretsMu there: retirement holds secretsMu before locking the pool.
type discoveryFenceKey struct{}
type discoveryFence struct {
	current    *atomic.Uint64
	generation uint64
}

// discoveryState is discoveryCtx plus the discovery generation the context
// was built under. The current run secrets ride on the context as values
// (runsecrets.WithSecrets), like the auth overrides.
func (r *mcpRegistry) discoveryState() (context.Context, uint64) {
	r.secretsMu.RLock()
	defer r.secretsMu.RUnlock()
	ctx := r.baseCtx
	for server, header := range r.discoveryAuth {
		ctx = mcpauthctx.WithAuthOverride(ctx, server, header)
	}
	generation := r.secretsGen.Load()
	ctx = context.WithValue(ctx, discoveryFenceKey{}, discoveryFence{&r.secretsGen, generation})
	return runsecrets.WithSecrets(ctx, r.secrets), generation
}

// discoveryGen returns the current discovery generation.
func (r *mcpRegistry) discoveryGen() uint64 {
	r.secretsMu.RLock()
	defer r.secretsMu.RUnlock()
	return r.secretsGen.Load()
}

// SetDiscoverySecrets replaces the run secrets; see MCPRegistry.
func (r *mcpRegistry) SetDiscoverySecrets(runID string, secrets map[string]string) {
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	r.setDiscoverySecretsLocked(runID, secrets)
}

func (r *mcpRegistry) setDiscoverySecretsLocked(runID string, secrets map[string]string) {
	next := maps.Clone(secrets)
	prev := r.secrets
	if len(prev) > 0 || len(next) > 0 {
		r.secretsGen.Add(1)
		r.dropServersReferencingLocked(prev, next)
	}
	r.secrets = next
	r.secretsOwner = runID
	runsecrets.SetCurrent(next)
}

// ClearDiscoverySecrets clears the run secrets while runID owns them; see
// MCPRegistry.
func (r *mcpRegistry) ClearDiscoverySecrets(runID string) {
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	if r.secretsOwner != runID {
		return
	}
	r.setDiscoverySecretsLocked("", nil)
}

// dropServersReferencingLocked drops the cached toolset of, and retires
// every pooled client of, each remote MCP server whose static headers
// reference a name in either map, so neither a toolset discovered under an
// old key nor a session opened with one is reused. Caller holds secretsMu.
func (r *mcpRegistry) dropServersReferencingLocked(maps ...map[string]string) {
	names := map[string]bool{}
	for _, m := range maps {
		for k := range m {
			names[k] = true
		}
	}
	if len(names) == 0 || config.Get() == nil {
		return
	}
	for server, m := range config.ResolveMCPServers() {
		if !isRemoteMCP(m) || !headersReference(m.Headers, names) {
			continue
		}
		r.mcpTools.Delete(server)
		r.pool.retireServer(server)
	}
}

// headersReference reports whether any header value references one of names
// as `$NAME`.
func headersReference(headers map[string]string, names map[string]bool) bool {
	for _, v := range headers {
		for _, n := range runsecrets.References(v) {
			if names[n] {
				return true
			}
		}
	}
	return false
}

// expandHeaderRefs resolves `$NAME` in the server's static header values:
// first from the run secrets on ctx (a pool run's runSecrets, or the
// registry's discovery map), then from opencode's own environment (a per-Job
// pod that got the key by envFrom). The static map is returned untouched
// when nothing references a name; otherwise a fresh copy is built. Values
// filled in from the environment are recorded for redaction.
func expandHeaderRefs(ctx context.Context, static map[string]string) map[string]string {
	var out map[string]string
	secrets := runsecrets.FromContext(ctx)
	for k, v := range static {
		expanded, fromEnv := runsecrets.Expand(v, secrets)
		if expanded == v {
			continue
		}
		runsecrets.NoteResolved(fromEnv)
		if out == nil {
			out = make(map[string]string, len(static))
			for k2, v2 := range static {
				out[k2] = v2
			}
		}
		out[k] = expanded
	}
	if out == nil {
		return static
	}
	return out
}

// errDiscoveryStale marks a discovery fetch whose generation moved on while
// it was in flight: its result was discarded, never cached.
var errDiscoveryStale = errors.New("MCP discovery fetch discarded: run secrets changed while it was in flight")

// redactToolList replaces every run-secret value in a tools/list result
// (names, descriptions, schemas) with the redaction marker. The result is
// returned untouched when nothing matched.
func redactToolList(ctx context.Context, res *mcp.ListToolsResult) *mcp.ListToolsResult {
	if res == nil {
		return res
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return res
	}
	red := runsecrets.Redact(ctx, string(raw))
	if red == string(raw) {
		return res
	}
	var out mcp.ListToolsResult
	if err := json.Unmarshal([]byte(red), &out); err != nil {
		// A replacement broke the JSON (it cannot, the marker holds no
		// quote or backslash, but never hand back an unredacted list).
		return &mcp.ListToolsResult{}
	}
	// The SDK writes a schema without properties with an empty properties
	// object, where mcp-go v0.43.2 left the member out. Reading the list
	// back must not turn "no properties" into "an empty set": the model
	// provider is sent what Info() returns.
	for i := range out.Tools {
		if i < len(res.Tools) && res.Tools[i].InputSchema.Properties == nil && len(out.Tools[i].InputSchema.Properties) == 0 {
			out.Tools[i].InputSchema.Properties = nil
		}
	}
	return &out
}

func (r *mcpRegistry) LoadedServers() map[string]bool {
	result := make(map[string]bool)
	r.mcpTools.Range(func(key, value any) bool {
		entry := value.(*toolsCacheEntry)
		select {
		case <-entry.done:
			if entry.err == nil && entry.data != nil && len(entry.data.Tools) > 0 {
				result[key.(string)] = true
			}
		default:
		}
		return true
	})
	return result
}

func (r *mcpRegistry) ServerTools(name string) []string {
	value, ok := r.mcpTools.Load(name)
	if !ok {
		return nil
	}
	entry := value.(*toolsCacheEntry)
	select {
	case <-entry.done:
		if entry.err != nil || entry.data == nil {
			return nil
		}
		names := make([]string, len(entry.data.Tools))
		for i, t := range entry.data.Tools {
			names[i] = t.Name
		}
		return names
	default:
		return nil
	}
}

func (r *mcpRegistry) LoadTools(filter *MCPRegistryFiler) <-chan tools.BaseTool {
	// All goroutines in one load, including inherited retries, belong to the
	// same run even when a replacement happens before they are scheduled.
	gen := r.discoveryGen()
	toolsCh := make(chan tools.BaseTool, 100)

	go func(filter *MCPRegistryFiler) {
		wg := sync.WaitGroup{}
		for name, m := range config.ResolveMCPServers() {
			if filter != nil && len(filter.ServerNames) != 0 && !slices.Contains(filter.ServerNames, name) {
				continue
			}

			wg.Add(1)
			go func(filter *MCPRegistryFiler) {
				defer wg.Done()

				serverTools := r.getToolsForGeneration(name, m, true, gen)
				for _, t := range serverTools {
					if filter != nil && len(filter.ToolNames) != 0 && !slices.Contains(filter.ToolNames, t.Info().Name) {
						continue
					}
					toolsCh <- t
				}
				r.Publish(pubsub.CreatedEvent, MCPServerEvent{
					Type:       MCPServerToolsLoaded,
					ServerName: name,
					ToolCount:  len(serverTools),
				})
			}(filter)
		}
		wg.Wait()
		close(toolsCh)
	}(filter)
	return toolsCh
}

const (
	ttl                = 30 * time.Minute
	mcpCallToolTimeout = 5 * time.Minute
	// mcpCallToolMaxOutputBytes is the default cap on a single MCP tool call's
	// output kept in the model context. Output beyond this is spilled to a temp
	// file and replaced with a head+tail preview. Overridable per server via
	// MCPServer.CallToolMaxOutputBytes.
	mcpCallToolMaxOutputBytes = 50 * 1024 // 50KB
)

// mcpInitTimeout bounds every wait on an MCP server becoming usable, or ceasing
// to be: a pooled client's connect (start + initialize, mcpClientPool.dial), a
// single cache fetch, the getTools waiter path's backstop on entry.done, and the
// budget after which closeMCPClient abandons a non-stdio close.
//
// Deliberately NOT per-server overridable the way callToolTimeoutSeconds is:
// tool latency is genuinely server-specific, but a handshake is one
// request/response with no work behind it, so a server that misses this budget
// is broken rather than slow.
//
// A var rather than a const so tests can shorten it; never mutated at runtime.
var mcpInitTimeout = 30 * time.Second

type toolsCacheEntry struct {
	done chan bool
	data *mcp.ListToolsResult
	ts   int64
	err  error
	del  atomic.Bool
	// gen is the discovery generation the fetch started under. A caller
	// never joins an in-flight fetch of another generation, and a fetch
	// whose generation moved on before it finished is discarded.
	gen uint64
}

func (entry *toolsCacheEntry) expired() bool {
	now := time.Now().UnixMilli()
	return now > entry.ts+ttl.Milliseconds()
}

// awaitCacheEntry waits for an in-flight MCP client-cache fetch to finish.
// Returns true when the entry became ready, false when the caller should give
// up and contribute no tools for this server.
//
// On give-up the entry is deliberately LEFT IN PLACE: the fetcher owns its
// lifecycle, matching what getToolsAttempt does when a fetch completes with
// entry.err set. Deleting it here would let a wedged fetcher's eventual close
// race a freshly stored entry.
//
// budget should be >= the fetcher's own fetchCtx budget so a healthy but
// slow-starting server is not skipped while its fetch is still legitimately in
// flight. Equal is not quite airtight — the fetcher can only close entry.done
// after its deadline plus its deferred close — so this is a backstop for a
// pathological fetcher, not the primary mechanism. The primary mechanism is
// that the fetch branch closes entry.done before closing its client.
func awaitCacheEntry(ctx context.Context, name string, entry *toolsCacheEntry, budget time.Duration) bool {
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-entry.done:
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		logging.Warn("MCP client cache wait exceeded the fetch budget; skipping server for this resolution",
			"server", name, "budget", budget)
		return false
	}
}

func (r *mcpRegistry) getTools(name string, m config.MCPServer) []tools.BaseTool {
	return r.getToolsAttempt(name, m, true)
}

// getToolsAttempt is getTools with an explicit "may I retry" budget.
// retryOnInheritedErr is true for the caller's first attempt and false
// for the one retry it is allowed, so the recursion is bounded at two.
func (r *mcpRegistry) getToolsAttempt(name string, m config.MCPServer, retryOnInheritedErr bool) []tools.BaseTool {
	return r.getToolsForGeneration(name, m, retryOnInheritedErr, r.discoveryGen())
}

func (r *mcpRegistry) getToolsForGeneration(name string, m config.MCPServer, retryOnInheritedErr bool, gen uint64) []tools.BaseTool {
	toolsToAdd := []tools.BaseTool{}
	discCtx, current := r.discoveryState()
	if current != gen {
		return toolsToAdd
	}
	entry := &toolsCacheEntry{done: make(chan bool), gen: gen}
	value, loaded := r.mcpTools.LoadOrStore(name, entry)

	if loaded {
		existing := value.(*toolsCacheEntry)
		if existing.gen > gen {
			return toolsToAdd
		}
		if existing.gen != gen && !isClosedBoolChan(existing.done) {
			// An in-flight fetch of another generation (started under a
			// previous run's secrets): never join it. Take its slot; it
			// discards its own result when it finishes.
			if r.mcpTools.CompareAndSwap(name, existing, entry) {
				loaded = false
			} else if v, ok := r.mcpTools.LoadOrStore(name, entry); ok {
				existing = v.(*toolsCacheEntry)
				if existing.gen != gen && !isClosedBoolChan(existing.done) {
					return toolsToAdd
				}
				entry = existing
			} else {
				loaded = false
			}
		} else {
			entry = existing
		}
	}

	if loaded {
		// cache/reuse — wait for the (possibly in-flight) fetch. Bounded rather
		// than bare: the fetcher closes entry.done from a defer, and a defer
		// does not run while the fetcher is still inside the function. Its own
		// requests do honour fetchCtx (Stdio.SendRequest selects on ctx.Done),
		// so the close budget is the only remaining way to overrun — belt and
		// braces alongside the defer reordering in the fetch branch below.
		// A waiter on a discarded fetch must not evict the replacement
		// entry or retry using the new run's credentials.
		if !awaitCacheEntry(discCtx, name, entry, mcpInitTimeout) || r.discoveryGen() != gen {
			return toolsToAdd
		}
		// entry is a pointer, and close(done) provides
		// happens-before: entry.data and entry.err are
		// visible directly
		if entry.expired() && entry.del.CompareAndSwap(false, true) {
			logging.Debug("MCP client cache expired", "server", name, "ts", entry.ts)
			r.mcpTools.CompareAndDelete(name, entry)
		} else {
			logging.Debug("MCP client cache is used", "server", name, "ts", entry.ts)
		}
	} else {
		// fetch — runs under the registry's own context, never a caller's.
		// The entry is shared by every concurrent and future waiter, so a
		// request-scoped context here lets one canceled caller destroy the
		// toolset of unrelated agents: an async `task` spawn builds the
		// subagent's toolset under the parent's parallel-tool-batch ctx,
		// and the batch is canceled as soon as the ack returns — with a
		// cold cache the subagent resolved zero MCP tools.
		// discoveryCtx is baseCtx plus the recorded per-run Authorization
		// overrides: values only, lifetime unchanged. A server whose only
		// credential is the run's token (the orchestrator MCP endpoint on a
		// pool pod) would otherwise 401 on initialize and contribute no
		// tools at all.
		fetchCtx, cancelFetch := context.WithTimeout(discCtx, mcpInitTimeout)
		defer cancelFetch()

		// The client comes from the pool, so the first tool call made under
		// the same headers reuses it instead of connecting again. The pool
		// connects under its own lifetime, which is baseCtx's too.
		var conn *mcpConn
		conn, entry.err = r.pool.acquire(fetchCtx, name, m)
		if entry.err != nil {
			if compositionServerDiagnostics(name) {
				logging.Error("Error starting MCP client", "server", name)
			} else {
				logging.Error("Error starting MCP client", "server", name, "cause", entry.err.Error())
			}
			close(entry.done)
			r.mcpTools.CompareAndDelete(name, entry)
			return toolsToAdd
		}
		defer close(entry.done)

		// Classified against baseCtx, not fetchCtx: fetchCtx expiring is our
		// own budget running out on a wedged client, which must evict it. A
		// release never blocks — a close it triggers runs in the background —
		// so it cannot hold entry.done shut for this server's waiters.
		entry.data, entry.err = conn.client.ListTools(fetchCtx, mcp.ListToolsRequest{})
		broken := mcpConnBroken(r.baseCtx, entry.err, conn.remote)
		r.pool.release(conn, broken)
		if broken && fetchCtx.Err() == nil {
			// tools/list has no side effects, so a pooled client that turned
			// out stale — a stdio server that exited while idle, a session the
			// server dropped — gets one retry on a fresh client within the same
			// budget. Without it the fetching agent would freeze an empty
			// toolset for this server.
			if conn, entry.err = r.pool.acquire(fetchCtx, name, m); entry.err == nil {
				entry.data, entry.err = conn.client.ListTools(fetchCtx, mcp.ListToolsRequest{})
				r.pool.release(conn, mcpConnBroken(r.baseCtx, entry.err, conn.remote))
			}
		}
		if r.discoveryGen() != entry.gen {
			// The run secrets changed while this fetch was in flight: its
			// result may have been discovered under another run's key, so it
			// is never cached, and the client it used (opened under those
			// headers) is retired.
			if conn != nil {
				r.pool.retireConn(conn)
			}
			entry.data, entry.err = nil, errDiscoveryStale
			r.mcpTools.CompareAndDelete(name, entry)
			return toolsToAdd
		}
		if entry.err == nil {
			entry.data = redactToolList(fetchCtx, entry.data)
		}
		if entry.err != nil {
			if compositionServerDiagnostics(name) || (conn != nil && conn.diagnostics.restricted.Load()) {
				logging.Error("Error listing MCP tools", "server", name)
			} else {
				logging.Error("Error listing MCP tools", "server", name, "cause", entry.err.Error())
			}
			r.mcpTools.CompareAndDelete(name, entry)
			return toolsToAdd
		}
		entry.ts = time.Now().UnixMilli()
		logging.Debug("MCP client cache is updated", "server", name, "ts", entry.ts)
	}

	if entry.err != nil {
		// We may have INHERITED this error from a fetch someone else was
		// already running — typically the boot-time one, which on a pool
		// pod runs before any per-run MCP token exists and therefore 401s.
		// Letting that verdict stand would freeze an empty toolset into
		// this caller's agent (sync.Once) for the agent's whole life.
		// The failing fetcher already removed the entry from the map, so
		// one retry here re-fetches under the credentials in effect NOW.
		// Bounded to a single extra attempt; a genuinely unreachable
		// server still costs at most two tries per caller.
		if loaded && retryOnInheritedErr {
			logging.Debug("MCP discovery inherited a failed fetch — retrying once under current credentials", "server", name)
			return r.getToolsForGeneration(name, m, false, gen)
		}
		return toolsToAdd
	}

	if entry.data != nil && r.discoveryGen() == gen {
		for _, t := range entry.data.Tools {
			toolsToAdd = append(toolsToAdd, newMCPTool(name, t, r.permissions, r.agentRegistry, r))
		}
	}
	return toolsToAdd
}

func isClosedBoolChan(ch chan bool) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func newMCPTool(
	name string,
	tool mcp.Tool,
	permissions permission.Service,
	reg agentregistry.Registry,
	mcpReg MCPRegistry,
) tools.BaseTool {
	return &mcpTool{
		mcpName:     name,
		tool:        tool,
		permissions: permissions,
		reg:         reg,
		mcpReg:      mcpReg,
	}
}

func (b *mcpTool) Info() tools.ToolInfo {
	required := b.tool.InputSchema.Required
	if required == nil {
		required = make([]string, 0)
	}
	return tools.ToolInfo{
		Name:        fmt.Sprintf("%s_%s", b.mcpName, b.tool.Name),
		Description: b.tool.Description,
		Parameters:  b.tool.InputSchema.Properties,
		Required:    required,
	}
}

func (b *mcpTool) Run(ctx context.Context, params tools.ToolCall) (tools.ToolResponse, error) {
	sessionID, messageID := tools.GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return tools.ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}

	action := b.reg.EvaluatePermission(string(tools.GetAgentID(ctx)), b.Info().Name, params.Input)
	switch action {
	case permission.ActionAllow:
	case permission.ActionDeny:
		return tools.NewEmptyResponse(), permission.DeniedByRule(b.Info().Name, params.Input)
	default:
		permissionDescription := fmt.Sprintf("execute %s with the following parameters: %s", b.Info().Name, params.Input)
		p := b.permissions.Request(ctx,
			permission.CreatePermissionRequest{
				SessionID:   sessionID,
				Path:        config.WorkingDirectory(),
				ToolName:    b.Info().Name,
				Action:      "execute",
				Description: permissionDescription,
				Params:      params.Input,
			},
		)
		if !p {
			return tools.NewEmptyResponse(), permission.ErrorPermissionDenied
		}
	}

	return b.mcpReg.CallTool(ctx, b.mcpName, b.tool.Name, params.Input), nil
}

// resolveCallToolTimeout returns the per-call timeout for an MCP server. A positive
// CallToolTimeoutSeconds in the server config overrides the default; 0 or omitted falls
// back to mcpCallToolTimeout.
func resolveCallToolTimeout(m config.MCPServer) time.Duration {
	if m.CallToolTimeoutSeconds > 0 {
		return time.Duration(m.CallToolTimeoutSeconds) * time.Second
	}
	return mcpCallToolTimeout
}

// resolveCallToolMaxOutputBytes returns the per-call output-size cap (bytes) for an MCP
// server. A positive CallToolMaxOutputBytes overrides the default; a negative value
// disables the cap entirely (unbounded, signalled as -1); 0 or omitted falls back to
// mcpCallToolMaxOutputBytes.
func resolveCallToolMaxOutputBytes(m config.MCPServer) int {
	switch {
	case m.CallToolMaxOutputBytes < 0:
		return -1
	case m.CallToolMaxOutputBytes > 0:
		return m.CallToolMaxOutputBytes
	default:
		return mcpCallToolMaxOutputBytes
	}
}

// errMCPCallTimeout marks a tools/call that ran out its own per-call timeout
// while the caller's ctx was still alive.
var errMCPCallTimeout = errors.New("mcp tool call timed out")

// callMCPTool sends one tools/call on a connected, initialized client and
// renders the result for the model. The error CallTool failed with comes back
// separately — nil when the server answered, a tool-level isError result
// included — so the caller can decide whether the client survives.
func callMCPTool(ctx context.Context, c MCPClient, toolName string, input string, callTimeout time.Duration, maxOutputBytes int) (tools.ToolResponse, error) {
	toolRequest := mcp.CallToolRequest{}
	toolRequest.Params.Name = toolName
	var args map[string]any
	if err := decodeToolJSON(input, &args); err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}
	toolRequest.Params.Arguments = args

	callCtx, cancelCall := context.WithTimeout(ctx, callTimeout)
	defer cancelCall()
	// Waited on rather than called inline: mcp-go's stdio transport writes the
	// request with no deadline, so a server that stopped reading its stdin
	// would hold the call past callTimeout. The abandoned goroutine ends when
	// the evicted client closes its pipe.
	type callOutcome struct {
		result *mcp.CallToolResult
		err    error
	}
	outcome := make(chan callOutcome, 1)
	go func() {
		result, err := c.CallTool(callCtx, toolRequest)
		outcome <- callOutcome{result, err}
	}()
	var result *mcp.CallToolResult
	var err error
	select {
	case o := <-outcome:
		result, err = o.result, o.err
	case <-callCtx.Done():
		err = transport.NewError(callCtx.Err())
	}
	if err != nil {
		// Only attribute the timeout to our per-call budget when the parent ctx is
		// still alive — otherwise the deadline came from upstream and reporting our
		// callTimeout would be misleading.
		if ctx.Err() == nil && callCtx.Err() == context.DeadlineExceeded {
			return tools.NewTextErrorResponse(fmt.Sprintf(
				"MCP tool %q timed out after %s — upstream MCP server did not respond. The agent should try a different approach or skip this step.",
				toolName, callTimeout,
			)), fmt.Errorf("%w: %w", errMCPCallTimeout, err)
		}
		return tools.NewTextErrorResponse(runsecrets.Redact(ctx, err.Error())), err
	}

	// Concatenate every content block. (Previously only the last block survived,
	// which silently dropped data for multi-block results — and would undercount
	// the output when applying the size cap below.)
	var sb strings.Builder
	textOnly := len(result.Content) > 0
	for _, v := range result.Content {
		if tc, ok := v.(mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		} else {
			textOnly = false
			fmt.Fprintf(&sb, "%v", mcpPrintedContent(v))
		}
	}

	// Cap the output kept in context; oversized results spill to a temp file and
	// are replaced with a head+tail preview pointing at it (the agent explores it
	// via grep/read/bash). This guards the context window against tools that
	// return very large payloads (e.g. multi-MB CI build logs). NewTextResponse
	// still applies the global backstop cap on top.
	// Run secrets are redacted first, so neither the spill file nor the
	// preview can hold one (a server that echoes the request headers).
	output := runsecrets.Redact(ctx, sb.String())
	if hidden, _ := ctx.Value(compositionChildKey{}).(bool); hidden && maxOutputBytes > 0 && len(output) > maxOutputBytes {
		resp := tools.NewTextResponse("MCP composition child exceeded its response size limit.")
		resp.IsError = result.IsError
		resp.MCPOutput = &tools.MCPOutputMetadata{
			TextOnly: textOnly,
			Limit:    &tools.MCPOutputLimit{MaxBytes: maxOutputBytes, ActualBytes: len(output)},
		}
		return resp, nil
	}
	preview, filePath := tools.PersistLargeOutput(output, toolName, "mcp", maxOutputBytes)
	if filePath != "" {
		logging.Info("MCP tool output capped",
			"tool", toolName, "totalBytes", len(output), "maxOutputBytes", maxOutputBytes, "file", filePath)
	}
	resp := tools.NewTextResponse(preview)
	resp.IsError = result.IsError
	resp.MCPOutput = &tools.MCPOutputMetadata{TextOnly: textOnly, Complete: filePath == "" && resp.Content == output}
	return resp, nil
}

// mcpPrintedContent returns a content block that is not text in the shape it
// is printed in. The model reads that print, so it stays what it was on
// mcp-go v0.43.2: a resource link is printed with the fields it had then,
// without the ones the SDK has added since, and a block is printed without
// its _meta. v0.43.2 did not decode the _meta of a block, so <nil> stood in
// its place; the SDK decodes it now, into a pointer, and the print would show
// an address that differs from call to call.
func mcpPrintedContent(v mcp.Content) any {
	switch block := v.(type) {
	case mcp.ResourceLink:
		return struct {
			mcp.Annotated
			Type        string
			URI         string
			Name        string
			Description string
			MIMEType    string
		}{block.Annotated, block.Type, block.URI, block.Name, block.Description, block.MIMEType}
	case mcp.ImageContent:
		block.Meta = nil
		return block
	case mcp.AudioContent:
		block.Meta = nil
		return block
	case mcp.EmbeddedResource:
		block.Meta = nil
		return block
	}
	return v
}

func (b *mcpTool) AllowParallelism(call tools.ToolCall, allCalls []tools.ToolCall) bool {
	return true
}

func (b *mcpTool) IsBaseline() bool { return false }
