// Package mcpserve exposes workspace CLI tool manifests over the Model
// Context Protocol (stdio), so Claude Code and any other MCP client consume
// the same definitions — and the same policy and executor — as opencode's
// native tools. `opencode tools serve` is the command around it.
package mcpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/opencode-ai/opencode/internal/clitool"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/permission"
)

// ServerName is the MCP implementation name announced on initialize.
const ServerName = "opencode-cli-tools"

// Source names the scratch-file prefix for spilled output in serve mode.
const Source = "clitool-mcp"

// handshakeRevisions are the protocol revisions the server answers
// initialize with: the ones mcp-go v0.43.2 knew, newest first. A client that
// asks for any other revision is answered with the newest of them, as it was
// before the SDK learned 2025-11-25; the SDK alone would answer with that.
var handshakeRevisions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// New builds an MCP server with one tool per manifest.
func New(manifests []*clitool.Manifest, version string) *server.MCPServer {
	hooks := &server.Hooks{}
	hooks.AddBeforeInitialize(pinHandshakeRevision)
	s := server.NewMCPServer(ServerName, version, server.WithToolCapabilities(false), server.WithHooks(hooks))
	for _, m := range manifests {
		s.AddTool(toolFor(m), handlerFor(m))
	}
	return s
}

// pinHandshakeRevision rewrites the revision a client asks for before the
// SDK picks the one to answer with. A request that names no revision is left
// alone: the SDK answers it with 2025-03-26, as before.
func pinHandshakeRevision(_ context.Context, _ any, request *mcp.InitializeRequest) {
	asked := request.Params.ProtocolVersion
	if asked == "" || slices.Contains(handshakeRevisions, asked) {
		return
	}
	request.Params.ProtocolVersion = handshakeRevisions[0]
}

// toolFor renders the manifest's input schema as a raw JSON Schema object.
func toolFor(m *clitool.Manifest) mcp.Tool {
	props, required := m.InputSchema()
	schema, _ := json.Marshal(map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	})
	return mcp.NewToolWithRawSchema(m.Name, m.FullDescription(), schema)
}

// lifetimeKey carries the context of the whole server to a tool handler.
type lifetimeKey struct{}

// handlerFor runs one call through the shared path: Prepare (input
// validation, template rendering, argument policy) → manifest default
// permission (deny refuses; ask and allow run — the MCP client owns the
// human prompt) → Exec → FormatResult → output cap.
func handlerFor(m *clitool.Manifest) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// A call runs under the context of the server, not of its request.
		// The SDK cancels the request's context when the client sends
		// notifications/cancelled for it, which would stop the process and
		// answer the call with an error. mcp-go v0.43.2 ignored that
		// notification: the call ran to its end and was answered.
		if lifetime, ok := ctx.Value(lifetimeKey{}).(context.Context); ok {
			ctx = lifetime
		}
		args := req.GetArguments()
		if args == nil {
			args = map[string]any{}
		}
		inv, err := m.Prepare(args)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		joined := clitool.JoinArgs(inv.Args)
		if act := permission.EvaluateToolPermissionWithDefault(m.Name, joined, nil, nil, m.PermissionDefault()); act == permission.ActionDeny {
			return mcp.NewToolResultError(fmt.Sprintf("denied by the tool's default permission for %q (manifest %s)", joined, m.Location)), nil
		}
		res := m.Exec(ctx, inv)
		text, isError := clitool.FormatResult(res)
		preview, _ := tools.PersistLargeOutput(text, m.Name, Source, m.MaxOutput())
		if isError {
			return mcp.NewToolResultError(preview), nil
		}
		return mcp.NewToolResultText(preview), nil
	}
}

// Serve runs the server over the given streams until ctx is cancelled or in
// is closed. Logs go to errLog (stderr in the command) so out carries only
// protocol messages.
func Serve(ctx context.Context, s *server.MCPServer, in io.Reader, out io.Writer, errLog *log.Logger) error {
	std := server.NewStdioServer(s)
	if errLog != nil {
		std.SetErrorLogger(errLog)
	}
	std.SetContextFunc(func(ctx context.Context) context.Context {
		return context.WithValue(ctx, lifetimeKey{}, ctx)
	})
	return std.Listen(ctx, in, out)
}
