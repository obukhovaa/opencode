package agent

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"testing"

	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

// The eviction rules hold against the error values of mcp-go v1.10.0: which
// errors retire a client (mcpConnBroken) and which prove that the request
// never ran, so that it may go out again (mcpRequestNotSent). The rules
// themselves did not change with the SDK; the values did, and the SDK gained
// some.
func TestMCPPool_EvictionOnSDKErrorValues(t *testing.T) {
	rpc := func(code int) error {
		details := mcp.JSONRPCErrorDetails{Code: code, Message: "from the server"}
		return details.AsError()
	}
	tests := []struct {
		name string
		err  error
		// Whether the client of a remote and of a stdio server is retired,
		// and whether the request counts as not sent.
		remote, stdio, notSent bool
	}{
		// Answers of a healthy session keep the client.
		{"method not found (-32601)", rpc(mcp.METHOD_NOT_FOUND), false, false, false},
		{"invalid params (-32602)", rpc(mcp.INVALID_PARAMS), false, false, false},
		{"internal error (-32603)", rpc(mcp.INTERNAL_ERROR), false, false, false},
		{"request interrupted (-32800)", rpc(mcp.REQUEST_INTERRUPTED), false, false, false},
		{"resource not found (-32002)", rpc(mcp.RESOURCE_NOT_FOUND), false, false, false},
		// Implementation-defined codes are how a remote server refuses a
		// session; a stdio client survives any answer.
		{"unknown session (-32000)", rpc(-32000), true, false, false},
		{"another server-defined code (-32001)", rpc(-32001), true, false, false},
		// Codes the SDK now gives a type of its own. They retire a remote
		// client as they did when they were plain errors.
		{"unsupported protocol version (-32022)", rpc(-32022), true, false, false},
		{"URL elicitation required (-32042)", rpc(-32042), true, false, false},
		// An answer the SDK cannot decode.
		{"undecodable answer", fmt.Errorf("failed to unmarshal response: %w", fmt.Errorf("unknown content type: mystery")), true, false, false},
		// Transport failures retire every client. Only the ones that prove
		// the request never ran allow sending it again.
		{"session lost (HTTP 404)", transport.NewError(fmt.Errorf("failed to send request: %w", transport.ErrSessionTerminated)), true, true, true},
		{"write to a stdio server that exited", transport.NewError(fmt.Errorf("failed to write request: %w", &os.PathError{Op: "write", Path: "|1", Err: syscall.EPIPE})), true, true, true},
		{"write to a closed pipe", transport.NewError(fmt.Errorf("failed to write request: %w", os.ErrClosed)), true, true, true},
		{"connection reset", transport.NewError(fmt.Errorf("failed to send request: %w", syscall.ECONNRESET)), true, true, false},
		{"deadline", transport.NewError(context.DeadlineExceeded), true, true, false},
		// New in the SDK. A closed transport does not tell whether the
		// request was written, so it is never sent again.
		{"transport closed", transport.NewError(transport.ErrTransportClosed), true, true, false},
		{"authorization required (HTTP 401)", transport.NewError(&transport.AuthorizationRequiredError{}), true, true, false},
		{"4xx on initialize", transport.NewError(transport.ErrLegacySSEServer), true, true, false},
		{"message over the size bound", transport.NewError(transport.ErrMessageTooLarge), true, true, false},
		{"redirect refused", transport.NewError(fmt.Errorf("failed to send request: %w", transport.ErrCrossOriginRedirect)), true, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if got := mcpConnBroken(ctx, tt.err, true); got != tt.remote {
				t.Errorf("retires a remote client = %v, want %v (%v)", got, tt.remote, tt.err)
			}
			if got := mcpConnBroken(ctx, tt.err, false); got != tt.stdio {
				t.Errorf("retires a stdio client = %v, want %v (%v)", got, tt.stdio, tt.err)
			}
			if got := mcpRequestNotSent(tt.err); got != tt.notSent {
				t.Errorf("counts as not sent = %v, want %v (%v)", got, tt.notSent, tt.err)
			}
		})
	}

	// The caller giving up retires nothing by itself.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if mcpConnBroken(gone, transport.NewError(context.Canceled), true) {
		t.Error("a caller that gave up retired the client")
	}
}
