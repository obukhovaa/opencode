#!/usr/bin/env bash
# Check the daemon's effective providers and admission lease with the built binary.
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
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

binary = str(Path(sys.argv[1]).resolve())
def exercise(provider):
    with tempfile.TemporaryDirectory() as root:
        home = Path(root) / "home"
        project = Path(root) / "project"
        home.mkdir()
        project.mkdir()
        env = {"PATH": os.environ["PATH"], "HOME": str(home), "XDG_CONFIG_HOME": str(home),
               "RUN_AS_DAEMON": "true", "ANTHROPIC_API_KEY": "fixture-key",
               "OPENCODE_SERVER_PASSWORD": "fixture-password"}
        env.update({k: os.environ[k] for k in ("OPENCODE_SESSION_PROVIDER_TYPE", "OPENCODE_MYSQL_DSN") if k in os.environ})
        config = {
            "providers": {"bedrock": {"apiKey": "fixture-key", "baseURL": "http://127.0.0.1:1/bedrock"}},
            "agents": {"coder": {"model": "bedrock.eu-claude-opus-5-5"}},
        }
        if provider == "kimi":
            env.update(OPENCODE_DAEMON_PROVIDER="kimi", LOCAL_ENDPOINT="http://127.0.0.1:1",
                       LOCAL_ENDPOINT_API_KEY="fixture-key")
            config["providers"]["kimi"] = {"apiKey": "fixture-key", "baseURL": env["LOCAL_ENDPOINT"]}
            config["agents"]["coder"]["model"] = "kimi.kimi-k3.1-pro-highspeed"
        (home / ".opencode.json").write_text(json.dumps(config))
        (project / ".opencode.json").write_text(json.dumps({
            "providers": {"vertexai": {"apiKey": "fixture-key", "disabled": False}},
        }))
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        auth = "Basic " + base64.b64encode(b"opencode:fixture-password").decode()
        def call(method, path, body=None, authenticated=True):
            headers = {"Content-Type": "application/json"}
            if authenticated:
                headers["Authorization"] = auth
            request = urllib.request.Request(
                f"http://127.0.0.1:{port}{path}",
                data=None if body is None else json.dumps(body).encode(),
                headers=headers, method=method)
            try:
                with urllib.request.urlopen(request, timeout=3) as reply:
                    return reply.status, json.load(reply)
            except urllib.error.HTTPError as error:
                return error.code, None

        with (project / "server.log").open("w+") as log:
            proc = subprocess.Popen([binary, "serve", "--port", str(port), "--hostname", "127.0.0.1"],
                                    cwd=project, stdout=log, stderr=log,
                                    env=env)
            try:
                for attempt in range(100):
                    if proc.poll() is not None:
                        log.seek(0)
                        raise RuntimeError("opencode exited: " + log.read()[-2500:])
                    try:
                        if call("GET", "/global/health")[0] == 200:
                            break
                    except urllib.error.URLError:
                        pass
                    time.sleep(0.1)
                else:
                    raise RuntimeError("opencode did not become ready")
                status, providers = call("GET", "/provider")
                assert status == 200 and providers["connected"] == [provider], providers
                assert [p["id"] for p in providers["all"]] == [provider]
                assert call("POST", "/agent/model/select", {
                    "providerID": "vertexai", "modelID": "vertexai.claude-sonnet-5-5",
                })[0] == 400
                assert call("GET", "/daemon/idle", authenticated=False)[0] == 401
                assert call("GET", "/daemon/idle") == (200, {"idle": True, "guard": "lease"})
                token = {"token": str(uuid.uuid4())}
                assert call("POST", "/daemon/drain", token)[0] == 200
                assert call("GET", "/daemon/idle")[1]["idle"] is False
                assert call("POST", "/daemon/drain", {"token": str(uuid.uuid4())})[0] == 409
                assert call("DELETE", "/daemon/drain", token)[0] == 200
                assert call("GET", "/daemon/idle")[1]["idle"] is True
                print(f"ok: daemon serves only {provider} and excludes competing restart leases")
            finally:
                proc.send_signal(signal.SIGTERM)
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()

for selected in ("bedrock", "kimi"):
    exercise(selected)
PY
