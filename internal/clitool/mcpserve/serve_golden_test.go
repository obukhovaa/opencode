package mcpserve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/clitool"
)

// The serve golden files hold what `opencode tools serve` answers to fixed
// scripts of JSON-RPC lines, as recorded on mcp-go v0.43.2. They are the
// reference for the SDK upgrade: a client of a protocol revision before
// 2026-07-28 has to get the same answers.
//
// The files are as they were recorded. To the scripts of this test, mcp-go
// v1.10.0 answers differently in the ways serveSinceUpgrade spells out. They
// are not all the differences: the server also checks malformed requests more
// strictly, refuses calls beyond its queue and no longer answers in the order
// of the requests. docs/mcp.md lists those under "SDK defaults", in the rows
// that start with serve-, and TestMCPSDKDefaults in internal/llm/agent has a
// case for each.
//
// Do not record the files again to make a failure go away. A difference means
// the server answers something else than it did; setting the variable below
// is for a change of the answers that is intended and reviewed, and
// serveSinceUpgrade goes when the files are recorded on a newer SDK.
const (
	serveGoldenDir       = "testdata/serve"
	serveGoldenUpdateEnv = "OPENCODE_UPDATE_TOOLS_SERVE_GOLDEN"
)

// serveExchange is one line of a script and the lines the server wrote before
// it took the next one.
type serveExchange struct {
	Sent     json.RawMessage   `json:"sent"`
	Received []json.RawMessage `json:"received"`
}

// serveCanonical re-encodes a JSON line with sorted keys and exact numbers.
// Text that is not JSON is kept as a string, so it still shows.
func serveCanonical(raw []byte) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		v = map[string]any{"notJSON": string(raw)}
	}
	out, err := json.Marshal(v)
	if err != nil {
		out, _ = json.Marshal(map[string]any{"notJSON": string(raw)})
	}
	return out
}

// serveSession runs one script against a fresh server. Every line is followed
// by a ping that only this function sends: the lines the server writes before
// the ping's answer belong to the script line, so a line that is never
// answered needs no timeout to be told apart.
func serveSession(t *testing.T, script []string) []serveExchange {
	t.Helper()
	wd := t.TempDir()
	parse := func(name, body string) *clitool.Manifest {
		m, err := clitool.Parse([]byte(body), filepath.Join(wd, name+".yaml"), wd)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	say := parse("say", "name: say\ndescription: Echo wrapper.\ncommand: /bin/echo\nargs:\n  deny: [\"-x\"]\npermission:\n  \"*\": allow\n  \"secret *\": deny\n")
	lookup := parse("lookup", `name: lookup
description: Looks a record up.
command: /bin/echo
mode: structured
parameters:
  query: {type: string, minLength: 1}
  format: {type: string, enum: [JSON, CSV]}
  limit: {type: integer, minimum: 1, maximum: 1000}
  verbose: {type: boolean}
required: [query]
argv:
  - find
  - ["--format", "{format}"]
  - ["--limit={limit}"]
  - ["--verbose", "{verbose}"]
  - "-q"
  - "{query}"
permission: allow
`)
	srv := New([]*clitool.Manifest{say, lookup}, "0.0.0-golden")

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, srv, inR, outW, log.New(io.Discard, "", 0)) }()

	lines := make(chan []byte, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
		for sc.Scan() {
			lines <- append([]byte(nil), sc.Bytes()...)
		}
	}()

	var exchanges []serveExchange
	for i, line := range script {
		sync := fmt.Sprintf("golden-sync-%d", i)
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write line %d: %v", i, err)
		}
		// A tool call runs on a worker and may be answered after a ping
		// that was sent later, so wait for its own answer first.
		wantID := serveRequestID(line)
		ex := serveExchange{Sent: serveCanonical([]byte(line)), Received: []json.RawMessage{}}
		if wantID != "" {
			ex.Received = append(ex.Received, serveReadUntil(t, lines, wantID, wd, true)...)
		}
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%q,"method":"ping"}`+"\n", sync); err != nil {
			t.Fatalf("write the ping after line %d: %v", i, err)
		}
		ex.Received = append(ex.Received, serveReadUntil(t, lines, `"`+sync+`"`, wd, false)...)
		exchanges = append(exchanges, ex)
	}

	inW.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
	return exchanges
}

// serveRequestID returns the id of a script line as it is written in JSON, or
// "" for a notification and for a line that is not JSON.
func serveRequestID(line string) string {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal([]byte(line), &msg); err != nil || len(msg.ID) == 0 || string(msg.ID) == "null" {
		return ""
	}
	return string(msg.ID)
}

// serveReadUntil reads server lines up to and including the one that answers
// id, and returns them without that one unless keep is set.
func serveReadUntil(t *testing.T, lines <-chan []byte, id, wd string, keep bool) []json.RawMessage {
	t.Helper()
	var got []json.RawMessage
	deadline := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("the server stopped writing before it answered %s", id)
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(line, &msg)
			answers := msg.Method == "" && string(msg.ID) == id
			if !answers || keep {
				// The manifests live in a temporary directory.
				got = append(got, serveCanonical(bytes.ReplaceAll(line, []byte(wd), []byte("<workdir>"))))
			}
			if answers {
				return got
			}
		case <-deadline:
			t.Fatalf("no answer to %s", id)
		}
	}
}

func checkServeGolden(t *testing.T, name string, exchanges []serveExchange) {
	t.Helper()
	got, err := json.MarshalIndent(exchanges, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join(serveGoldenDir, name+".golden.json")
	if os.Getenv(serveGoldenUpdateEnv) != "" {
		if err := os.MkdirAll(serveGoldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s", path)
		return
	}
	recorded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	// Both sides go through the same encoder, so only content can differ.
	now := serveReencode(t, got, nil)
	want := serveReencode(t, recorded, serveSinceUpgrade)
	if !bytes.Equal(now, want) {
		t.Errorf("the server no longer answers what %s holds (with the differences of serveSinceUpgrade applied).\n--- answered now\n%s--- expected\n%s", path, now, want)
	}
}

// serveReencode decodes exchanges, applies change to them when it is set, and
// encodes them again with sorted keys.
func serveReencode(t *testing.T, raw []byte, change func([]map[string]any)) []byte {
	t.Helper()
	var exchanges []map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&exchanges); err != nil {
		t.Fatalf("decode exchanges: %v", err)
	}
	if change != nil {
		change(exchanges)
	}
	out, err := json.MarshalIndent(exchanges, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

// serveModernRevision is the key under which a request of the 2026-07-28
// revision names its revision.
const serveModernRevision = "io.modelcontextprotocol/protocolVersion"

// serveSinceUpgrade turns the answers recorded on mcp-go v0.43.2 into the
// answers of v1.10.0. These are the differences that show in the scripts of
// this test and that no option of the SDK's server takes back; docs/mcp.md
// lists each under "SDK defaults":
//
//   - serve-tool-annotations: a tool without annotations is listed without
//     an "annotations" member. It carried an empty object.
//   - serve-unsupported-method-texts: completion/complete and tasks/list are
//     still refused with -32601, in other words.
//   - serve-requests-of-2026-07-28: a request that carries that revision in
//     _meta is answered in the form of that revision, server/discover
//     included. The metadata was ignored and server/discover was an unknown
//     method. Without the metadata server/discover is still refused with
//     -32601, in other words.
func serveSinceUpgrade(exchanges []map[string]any) {
	texts := map[string]string{
		"Method completion/complete not found": "completions not supported",
		"Method tasks/list not found":          "tasks not supported",
		"Method server/discover not found":     `"server/discover" requires protocol version 2026-07-28 or later`,
	}
	serverInfo := map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": ServerName, "version": "0.0.0-golden"}}
	for _, exchange := range exchanges {
		sent, _ := exchange["sent"].(map[string]any)
		params, _ := sent["params"].(map[string]any)
		meta, _ := params["_meta"].(map[string]any)
		modern := meta[serveModernRevision] == "2026-07-28"
		received, _ := exchange["received"].([]any)
		for _, r := range received {
			answer, _ := r.(map[string]any)
			if modern && sent["method"] == "server/discover" {
				delete(answer, "error")
				answer["result"] = map[string]any{
					"_meta":             serverInfo,
					"cacheScope":        "private",
					"capabilities":      map[string]any{"tools": map[string]any{}},
					"resultType":        "complete",
					"supportedVersions": []any{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"},
					"ttlMs":             0,
				}
			}
			if failure, ok := answer["error"].(map[string]any); ok {
				if text, ok := failure["message"].(string); ok && texts[text] != "" {
					failure["message"] = texts[text]
				}
			}
			result, _ := answer["result"].(map[string]any)
			if listed, ok := result["tools"].([]any); ok {
				for _, entry := range listed {
					tool, _ := entry.(map[string]any)
					if annotations, ok := tool["annotations"].(map[string]any); ok && len(annotations) == 0 {
						delete(tool, "annotations")
					}
				}
				if modern {
					result["cacheScope"] = "private"
					result["ttlMs"] = 0
				}
			}
			if modern && result != nil && sent["method"] != "server/discover" {
				result["_meta"] = serverInfo
				result["resultType"] = "complete"
			}
		}
	}
}

func serveInitialize(revision string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"golden-client","version":"1"}}}`, revision)
}

func TestServeGolden(t *testing.T) {
	// A whole session of a client that asks for 2025-06-18: the handshake,
	// listing, calls that run, calls that are refused, and requests for
	// things the server does not offer.
	t.Run("session", func(t *testing.T) {
		checkServeGolden(t, "session", serveSession(t, []string{
			serveInitialize("2025-06-18"),
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":"text-id","method":"ping"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{}}`,
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"say","arguments":{"args":["hello","world"]}}}`,
			`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"say","arguments":{"args":["-x"]}}}`,
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"say","arguments":{"args":["secret","thing"]}}}`,
			`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"say"}}`,
			`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"say","arguments":{"args":"not a list"}}}`,
			`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"lookup","arguments":{"query":"find me","format":"CSV","limit":5,"verbose":true}}}`,
			`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"lookup","arguments":{"format":"CSV"}}}`,
			`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"absent","arguments":{}}}`,
			`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"say","arguments":{"args":["with meta"]},"_meta":{"progressToken":"p-1"}}}`,
			`{"jsonrpc":"2.0","id":14,"method":"resources/list"}`,
			`{"jsonrpc":"2.0","id":15,"method":"resources/templates/list"}`,
			`{"jsonrpc":"2.0","id":16,"method":"resources/read","params":{"uri":"file:///nowhere"}}`,
			`{"jsonrpc":"2.0","id":17,"method":"prompts/list"}`,
			`{"jsonrpc":"2.0","id":18,"method":"logging/setLevel","params":{"level":"debug"}}`,
			`{"jsonrpc":"2.0","id":19,"method":"completion/complete","params":{"ref":{"type":"ref/prompt","name":"none"},"argument":{"name":"a","value":"b"}}}`,
			`{"jsonrpc":"2.0","id":20,"method":"tasks/list"}`,
			`{"jsonrpc":"2.0","id":21,"method":"unknown/method"}`,
			`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5,"reason":"too late"}}`,
			`{"jsonrpc":"2.0","method":"notifications/unknown"}`,
			`{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"say","arguments":{"args":["after everything"]}}}`,
		}))
	})

	// What the server makes of each revision a client may ask for.
	for _, revision := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25", "2026-07-28", "1999-01-01", ""} {
		name := "initialize_" + strings.ReplaceAll(revision, "-", "_")
		if revision == "" {
			name = "initialize_no_revision"
		}
		t.Run(name, func(t *testing.T) {
			checkServeGolden(t, name, serveSession(t, []string{
				serveInitialize(revision),
				`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
				`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			}))
		})
	}

	// Requests of the 2026-07-28 revision: the discovery request, and a
	// listing and a call that carry the revision in _meta and follow no
	// handshake.
	t.Run("requests_of_2026_07_28", func(t *testing.T) {
		meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"golden-client","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
		checkServeGolden(t, "requests_of_2026_07_28", serveSession(t, []string{
			`{"jsonrpc":"2.0","id":1,"method":"server/discover"}`,
			`{"jsonrpc":"2.0","id":2,"method":"server/discover","params":{` + meta + `}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{` + meta + `}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"say","arguments":{"args":["modern"]},` + meta + `}}`,
		}))
	})

	// Requests that follow no handshake at all, and lines that are no
	// JSON-RPC.
	t.Run("no_handshake", func(t *testing.T) {
		checkServeGolden(t, "no_handshake", serveSession(t, []string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"say","arguments":{"args":["early"]}}}`,
			`{"jsonrpc":"2.0","id":3,`,
			`not json at all`,
			`{"jsonrpc":"1.0","id":4,"method":"ping"}`,
			`{"id":5,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":6}`,
			`[{"jsonrpc":"2.0","id":7,"method":"ping"}]`,
			`{"jsonrpc":"2.0","id":8,"method":"ping"}`,
		}))
	})
}
