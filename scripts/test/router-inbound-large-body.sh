#!/usr/bin/env bash
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail
REPO_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
FIXTURE_DIR="$(mktemp -d)"
SERVER_PID=""
cleanup() {
  if [[ -n "$SERVER_PID" ]]; then kill -INT "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true; fi
  rm -rf "$FIXTURE_DIR"
}
trap cleanup EXIT
if [[ -n "${1:-}" ]]; then BIN="$1"; else BIN="$FIXTURE_DIR/opencode"; (cd "$REPO_DIR" && go build -o "$BIN" .); fi
cat > "$FIXTURE_DIR/.opencode.json" <<'JSON'
{"providers":{"anthropic":{"apiKey":"fixture","baseURL":"http://127.0.0.1:1"}},"router":{"questionMode":"interactive","channels":{"external":{"enabled":true,"consumers":[{"id":"fixture","enabled":true,"relayUrl":"http://127.0.0.1:1","relayCredential":"fixture"}]}}},"agents":{"coder":{"model":"claude-5.5-sonnet","maxTokens":1000}}}
JSON
PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
(cd "$FIXTURE_DIR" && exec "$BIN" serve --hostname 127.0.0.1 --port "$PORT") >"$FIXTURE_DIR/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 60); do
  if curl -sf "http://127.0.0.1:$PORT/global/health" >/dev/null; then break; fi
  sleep 0.25
done
python3 - "$PORT" <<'PY'
import base64,json,sys,http.client

def send(path,body):
    connection=http.client.HTTPConnection('127.0.0.1',int(sys.argv[1]),timeout=30)
    try:
        try:
            connection.request('POST',path,body,{'Content-Type':'application/json'})
        except BrokenPipeError:
            # A bounded server may send 413 and stop reading before the client
            # finishes its oversized body. Read and assert that real response.
            pass
        response=connection.getresponse()
        raw=response.read()
        try: return response.status,json.loads(raw)
        except ValueError: raise AssertionError((response.status,raw[:100]))
    finally:
        connection.close()
raw=b'%PDF-1.7\n'+b'p'*(45*1024*1024//2-9)
body=json.dumps({'peer':{'channel':'external','identity':'fixture','peerId':'fixture'},'messages':[{'id':'large-body-fixture','attachments':[{'fileName':'book.pdf','mimeType':'application/pdf','content':base64.b64encode(raw).decode()}]}]}).encode()
assert len(body)>30*1024*1024
status,result=send('/router/inbound',body)
assert status==202,(status,result)
status,result=send('/router/inbound',b'x'*(41*1024*1024))
assert status==413 and result['bodyTooLarge'] and result['limitBytes']==40*1024*1024,(status,result)
status,result=send('/router/send',b'x'*(2*1024*1024))
assert status==413 and result['limitBytes']==1024*1024,(status,result)
print('PASS: 30 MiB inbound accepted; 41 MiB inbound and 2 MiB send refused with bounded-body contract')
PY
