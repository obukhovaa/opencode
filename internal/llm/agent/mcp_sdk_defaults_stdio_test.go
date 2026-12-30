//go:build !windows

package agent

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/opencode-ai/opencode/internal/config"
)

// The cases of TestMCPSDKDefaults that start a stdio server.
var sdkStdioCases = map[string]func(*testing.T){
	"stdio-stderr":       sdkStdioStderr,
	"stdio-server-exit":  sdkStdioServerExit,
	"stdio-close":        sdkStdioClose,
	"stdio-cancellation": sdkStdioCancellation,
}

// sdkStdioHelperEnv turns the test binary into a stdio server written by
// hand; its value is "<mode>|<directory>".
const sdkStdioHelperEnv = "OPENCODE_MCP_SDK_DEFAULTS_HELPER"

// TestMCPSDKDefaultsStdioHelper is not a test. It answers as the servers of
// the wire golden test do, and:
//   - a call of the tool "die" ends the process without an answer;
//   - in mode "slow-exit" the server takes 2.5 seconds to exit once its stdin
//     is closed, and leaves the file "exited" in the directory. A SIGTERM in
//     that time leaves the file "signalled" instead.
func TestMCPSDKDefaultsStdioHelper(t *testing.T) {
	value := os.Getenv(sdkStdioHelperEnv)
	if value == "" {
		t.Skip("helper process for TestMCPSDKDefaults")
	}
	mode, dir, _ := strings.Cut(value, "|")
	if mode == "slow-exit" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		go func() {
			<-signals
			_ = os.WriteFile(filepath.Join(dir, "signalled"), nil, 0o600)
			os.Exit(1)
		}()
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for in.Scan() {
		line := in.Bytes()
		if bytes.Contains(line, []byte(`"name":"die"`)) {
			os.Exit(0)
		}
		if _, answer := wireAnswer(line, wireBehaviour{}); answer != nil {
			if _, err := os.Stdout.Write(append(answer, '\n')); err != nil {
				os.Exit(2)
			}
		}
	}
	if mode == "slow-exit" {
		time.Sleep(2500 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(dir, "exited"), nil, 0o600)
	}
	os.Exit(0)
}

func sdkStdioHelper(mode, dir string) config.MCPServer {
	return config.MCPServer{
		Type:    config.MCPStdio,
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPSDKDefaultsStdioHelper$"},
		Env:     []string{sdkStdioHelperEnv + "=" + mode + "|" + dir},
	}
}

// Every line a server writes to stderr reaches the debug log, also when it
// writes more at once than a pipe holds. The SDK alone keeps the newest
// 64 KiB for a reader that falls behind.
func sdkStdioStderr(t *testing.T) {
	logs := captureMCPDiagnostics(t)
	reg := newStdioPoolRegistry(t, stdioHelperServer("exit"))
	const calls = 2
	for range calls {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		resp := reg.CallTool(ctx, "helper", "spam", "{}")
		cancel()
		if resp.IsError || resp.Content != "ok" {
			t.Fatalf("spam call: %+v", resp)
		}
	}
	// The helper writes 256 lines of x per call.
	logged := func() int { return strings.Count(logs.String(), "line=xxxxxxxx") }
	eventually(t, "every line of stderr to be logged", func() bool { return logged() >= calls*256 })
	if got := logged(); got != calls*256 {
		t.Errorf("%d lines of stderr logged, want %d", got, calls*256)
	}
}

// What a server that exits does to its calls is what it did on v0.43.2. The
// SDK alone fails every running and later request as soon as stdout ends,
// with an error that does not tell whether the request was written.
func sdkStdioServerExit(t *testing.T) {
	// A call that is running when the server exits waits for its deadline.
	t.Run("call in progress", func(t *testing.T) {
		m := sdkStdioHelper("", t.TempDir())
		m.CallToolTimeoutSeconds = 1
		reg := newWireRegistry(t, m)
		wireCall(t, reg)
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		resp := reg.CallTool(ctx, "golden", "die", "{}")
		if !resp.IsError || !strings.Contains(resp.Content, "timed out after 1s") {
			t.Errorf("call = %+v, want the call timeout", resp)
		}
		if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
			t.Errorf("the call failed after %s, before its deadline", elapsed)
		}
		wireCall(t, reg)
	})
	// A call made after the server exited is written to the dead pipe, fails
	// as not sent, and goes out again on a new process.
	t.Run("call after the exit", func(t *testing.T) {
		reg := newStdioPoolRegistry(t, stdioHelperServer("exit"))
		first := callPID(t, reg)
		if resp := reg.CallTool(context.Background(), "helper", "exit", "{}"); resp.IsError || resp.Content != "bye" {
			t.Fatalf("exit call: %+v", resp)
		}
		eventually(t, "the helper to exit", func() bool { return processGone(first) || !processRunning(first) })
		if pid := callPID(t, reg); pid == first {
			t.Fatalf("call ran in the exited process %d", pid)
		}
	})
}

// Closing a client closes the server's stdin and waits; signals come from
// closeMCPClient alone, after mcpCloseGrace. The SDK alone sends SIGTERM two
// seconds after it closed stdin.
func sdkStdioClose(t *testing.T) {
	withCloseGrace(t, 20*time.Second)
	dir := t.TempDir()
	reg := newWireRegistry(t, sdkStdioHelper("slow-exit", dir))
	wireCall(t, reg)
	reg.pool.retireServer("golden")
	eventually(t, "the server to exit on its own", func() bool {
		_, err := os.Stat(filepath.Join(dir, "exited"))
		return err == nil
	})
	if _, err := os.Stat(filepath.Join(dir, "signalled")); err == nil {
		t.Error("the server was signalled before the grace was over")
	}
}

// A stdio server is told nothing about a call its caller gave up on. The SDK
// alone sends notifications/cancelled.
//
// The call is abandoned on a client that stays open. The registry closes the
// client of an abandoned call at once, and the SDK sends its notification
// off the caller's path, so there the notification mostly loses to the close
// and a server would not see it either way.
func sdkStdioCancellation(t *testing.T) {
	record := filepath.Join(t.TempDir(), "stdio.jsonl")
	reg := newWireRegistry(t, wireStdioConfig(record))
	conn := sdkAcquire(t, reg)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	hang := mcp.CallToolRequest{}
	hang.Params.Name = "hang"
	if _, err := conn.client.CallTool(ctx, hang); err == nil {
		t.Fatal("the abandoned call succeeded")
	}
	// Time for a notification to be written, and one more call behind it:
	// the server reads its input in order, so what was written before this
	// call is in the record when the call is answered.
	time.Sleep(200 * time.Millisecond)
	if _, err := conn.client.CallTool(context.Background(), sdkEchoRequest()); err != nil {
		t.Fatalf("the call after the abandoned one: %v", err)
	}
	entries := wireStdioEntries(t, record)
	for _, e := range entries {
		if bytes.Contains(e.Message, []byte("notifications/cancelled")) {
			t.Errorf("the server was sent %s", e.Message)
		}
	}
	// initialize, notifications/initialized, the abandoned call, the call
	// after it.
	if len(entries) != 4 {
		t.Errorf("the server received %d messages, want 4", len(entries))
	}
}
