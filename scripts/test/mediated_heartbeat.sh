#!/usr/bin/env bash
# Exercise the daemon entrypoint and a due agenda with a local chat server.
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail

binary="${1:-}"
if [ -z "$binary" ]; then
    binary="$(mktemp)"
    trap 'rm -f "$binary"' EXIT
    (cd "$(dirname "$0")/../.." && go build -o "$binary" .)
fi

python3 - "$binary" <<'PY'
import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import queue
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

posts = queue.Queue()
unexpected = []


class Chat(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        unexpected.append(self.path)
        self.send_error(404)

    def do_POST(self):
        if self.path != "/api/v4/posts":
            unexpected.append(self.path)
            self.send_error(404)
            return
        post = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        data = json.dumps(dict(post, id="post-1")).encode()
        self.send_response(201)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
        posts.put(post["message"])


with tempfile.TemporaryDirectory() as root, ThreadingHTTPServer(("127.0.0.1", 0), Chat) as chat:
    threading.Thread(target=chat.serve_forever, daemon=True).start()
    work = Path(root)
    config = {
        "data": {"directory": str(work / "data")},
        "providers": {"kimi": {"apiKey": "fixture", "baseURL": "http://127.0.0.1:1"}},
        "agents": {"coder": {"model": "kimi.kimi-k3.1-pro"}},
        "router": {"channels": {"mattermost": {"enabled": True, "instances": [{
            "enabled": True, "inbound": "disabled", "id": "default",
            "accessToken": "fixture", "serverUrl": f"http://127.0.0.1:{chat.server_port}",
        }]}}},
    }
    (work / ".opencode.json").write_text(json.dumps(config))
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    env = dict(PATH=os.environ["PATH"], HOME=root, XDG_CONFIG_HOME=root,
               RUN_AS_DAEMON="true", OPENCODE_SERVER_PASSWORD="fixture",
               OPENCODE_DAEMON_PROVIDER="kimi", LOCAL_ENDPOINT_API_KEY="fixture",
               LOCAL_ENDPOINT="http://127.0.0.1:1", OPENCODE_BRIDGE_JOB_ID="runtime-1",
               OPENCODE_MEDIATED_HEARTBEAT_OWNER="runtime-1/mattermost/default")

    def call(path, body=None):
        auth = base64.b64encode(b"opencode:fixture").decode()
        request = urllib.request.Request(
            f"http://127.0.0.1:{port}" + path,
            headers={"Authorization": "Basic " + auth, "Content-Type": "application/json"},
            data=json.dumps(body).encode() if body is not None else None)
        with urllib.request.urlopen(request, timeout=3) as response:
            return json.load(response)

    proc = subprocess.Popen([str(Path(sys.argv[1]).resolve()), "serve", "--hostname",
                             "127.0.0.1", "--port", str(port)], cwd=work, env=env,
                            stdout=subprocess.DEVNULL)
    try:
        for _ in range(100):
            if proc.poll() is not None:
                raise RuntimeError("daemon exited before startup")
            try:
                call("/global/health")
                break
            except urllib.error.URLError:
                time.sleep(0.1)
        else:
            raise RuntimeError("daemon did not become ready")
        session = call("/session", {"title": "Scheduled check"})
        peer = {"channel": "mattermost", "identity": "default", "peerId": "chat-1"}
        binding = call("/router/bind", {"sessionId": session["id"], "peers": [peer]})
        assert binding["results"][0].get("sessionId") == session["id"], binding
        call("/router/inbound", {"peer": peer, "text": "/heartbeat on every 10m hours all"})
        reply = posts.get(timeout=5)
        assert "Heartbeat is on" in reply and "do not run" not in reply, reply
        # An empty agenda emits a single notice without a model call. Move only
        # this disposable fixture's slot into the past to exercise the real timer.
        with sqlite3.connect(work / "data/opencode.db") as db:
            assert db.execute("UPDATE bridge_heartbeats SET next_beat_at = 1").rowcount == 1
        notice = posts.get(timeout=47)
        assert "skipped" in notice and "HEARTBEAT.md" in notice, notice
        assert not unexpected, unexpected
        assert posts.empty()
        print("PASS: managed daemon ran a scheduled check with no platform listener")
    finally:
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
        chat.shutdown()
PY
