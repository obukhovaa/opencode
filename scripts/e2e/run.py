"""One private OpenCode home per E2E script, including direct and release runs."""
import argparse
from contextlib import nullcontext
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from urllib.parse import urlsplit

# Python -I excludes even the script directory from imports.
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from mysql_sandbox import mysql_container

ROOT = Path(__file__).resolve().parents[2]
TESTS = ROOT / "scripts/test"
LIVE = {"attachments.sh", "deferred_tools_native.sh", "grep.sh"}
# Scripts that exercise session storage run on both backends. Other scripts
# run once, without a DSN. Go integration tests take a dedicated test DSN.
GO_STORAGE = {"flow_chat_progress.sh", "session_flows.sh", "session_paging.sh"}
STORAGE = LIVE | GO_STORAGE | {
    "acp.sh", "background.sh", "daemon_runtime.sh", "mcp_composition.sh",
    "pool_mode.sh", "serve.sh", "serve_sigterm.sh", "inference_payloads.sh", "tui_workflows.sh",
}
DEFAULT_MODEL = "bedrock.claude-sonnet-5-5"


def live_settings():
    required = ("LLM_PROVIDER_API_KEY", "LLM_PROVIDER_API_URL")
    missing = [key for key in required if not os.environ.get(key, "").strip()]
    if missing:
        sys.exit("Live E2E requires " + " and ".join(missing) +
                 ". See .agents/skills/e2e-setup/SKILL.md or run make test-e2e-offline.")
    settings = {key: os.environ[key] for key in required}
    try:
        url = urlsplit(settings["LLM_PROVIDER_API_URL"])
        valid = (url.scheme in ("http", "https") and url.hostname and
                 url.username is None and not url.query and not url.fragment)
    except ValueError:
        valid = False
    if not valid:
        sys.exit("LLM_PROVIDER_API_URL must be an HTTP(S) base URL without credentials or query.")

    model = os.environ.get("OPENCODE_TEST_MODEL") or DEFAULT_MODEL
    schema = json.loads((ROOT / "opencode-schema.json").read_text())
    if model not in schema["definitions"]["agent"]["properties"]["model"]["anyOf"][0]["enum"]:
        sys.exit("Unknown OPENCODE_TEST_MODEL. Use an OpenCode model ID from opencode-schema.json.")
    settings["OPENCODE_TEST_MODEL"] = model
    if model.startswith("gemini-"):
        sys.exit("The direct Gemini adapter ignores the gateway URL. Use a VertexAI model for Gemini.")
    if model.startswith("yandexcloud."):
        folder = os.environ.get("YANDEXCLOUD_FOLDER_ID")
        if not folder:
            sys.exit("YandexCloud E2E requires YANDEXCLOUD_FOLDER_ID.")
        settings["YANDEXCLOUD_FOLDER_ID"] = folder
    if model.startswith("vertexai."):
        for key in ("VERTEXAI_PROJECT", "VERTEXAI_LOCATION", "VERTEXAI_LOCATION_COUNT"):
            if os.environ.get(key):
                settings[key] = os.environ[key]
            elif key != "VERTEXAI_LOCATION_COUNT":
                sys.exit(f"VertexAI E2E requires {key}.")
    return settings


def environment(home, caches, settings):
    # Allowlist from scratch. In particular, do not inherit OPENCODE_*, Git
    # hook variables, AGENTS_MEMORY_HOME, other providers or direnv state.
    config = home / ".config"
    config.mkdir(parents=True)
    (home / ".e2e").touch()
    env = dict(caches, PATH=os.environ["PATH"], LC_ALL="C", HOME=str(home),
               E2E_HOME=str(home), XDG_CONFIG_HOME=str(config),
               XDG_CACHE_HOME=str(home / ".cache"), TMPDIR=str(home.parent))
    if "GOFLAGS" in os.environ:
        env["GOFLAGS"] = os.environ["GOFLAGS"]
    if settings:
        env.update(settings, OPENCODE_PROFILE="e2e")
        profile = config / "opencode-e2e"
        profile.mkdir()
        data = json.loads(Path(__file__).with_name("profile.json").read_text())
        # Direct Anthropic and OpenAI IDs have no provider prefix.
        model = settings["OPENCODE_TEST_MODEL"]
        native = {"claude": "anthropic", "gpt": "openai"}
        provider = native.get(model.split("-", 1)[0], model.split(".", 1)[0])
        data["providers"] = {provider: data["providers"]["bedrock"]}
        (profile / ".opencode.json").write_text(json.dumps(data))
    return env


def run_script(script, binary, caches, settings, backend, mysql):
    print(f"── {script.name} [{backend}] ──", flush=True)
    with tempfile.TemporaryDirectory(prefix="oc-") as sandbox:
        env = environment(Path(sandbox) / "home", caches, settings if script.name in LIVE else {})
        if script.name == "mcp_composition.sh" and "MCP_COMPOSITION_ARTIFACT_DIR" in os.environ:
            env["MCP_COMPOSITION_ARTIFACT_DIR"] = str(Path(os.environ["MCP_COMPOSITION_ARTIFACT_DIR"]) / backend)
        if mysql:
            database, dsn = mysql.database()
            if script.name in GO_STORAGE or script.name in {"inference_payloads.sh", "tui_workflows.sh"}:
                env["TEST_MYSQL_DSN"] = dsn
            if script.name not in GO_STORAGE:
                env.update(OPENCODE_SESSION_PROVIDER_TYPE="mysql", OPENCODE_MYSQL_DSN=dsn)
        elif backend == "sqlite":
            env["OPENCODE_SESSION_PROVIDER_TYPE"] = "sqlite"
        cmd = ["bash", script] + ([binary] if binary else [])
        if subprocess.call(cmd, cwd=ROOT, env=env):
            return False
        if mysql:
            mysql.verify(database, script.name)
        return True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--offline", action="store_true")
    mode.add_argument("--live", action="store_true")
    mode.add_argument("--script", type=Path)
    parser.add_argument("--keep-going", action="store_true")
    parser.add_argument("binary", nargs="?", type=Path)
    args = parser.parse_args()
    selection = os.environ.get("E2E_DB", "both")
    if selection not in ("both", "mysql", "sqlite"):
        parser.error("E2E_DB must be both, sqlite or mysql")
    scripts = sorted(p for p in TESTS.glob("*.sh") if os.access(p, os.X_OK))
    if args.script:
        script = args.script.resolve()
        if script not in scripts:
            parser.error("expected an executable scripts/test/*.sh")
        scripts = [script]
    elif args.offline:
        scripts = [p for p in scripts if p.name not in LIVE]
    elif args.live:
        scripts = [p for p in scripts if p.name in LIVE]
    if not scripts:
        parser.error("no E2E scripts selected")
    settings = live_settings() if any(p.name in LIVE for p in scripts) else {}

    if selection != "sqlite" and any(p.name in STORAGE for p in scripts):
        try:
            subprocess.run(["docker", "info"], check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.DEVNULL, timeout=15)
        except (OSError, subprocess.SubprocessError):
            sys.exit("MySQL E2E requires a running local Docker daemon. Use E2E_DB=sqlite for SQLite alone.")

    # Resolve before changing HOME to reuse the toolchain and module cache.
    caches = json.loads(subprocess.check_output(
        ["go", "env", "-json", "GOPATH", "GOMODCACHE", "GOCACHE"], cwd=ROOT))
    with tempfile.TemporaryDirectory(prefix="oc-build-") as build:
        binary = args.binary.resolve() if args.binary else None
        if binary and not (binary.is_file() and os.access(binary, os.X_OK)):
            parser.error("expected a path to an executable OpenCode binary")
        if not binary and (not args.script or args.script.name in LIVE):
            binary = Path(build) / "opencode"
            env = environment(Path(build) / "home", caches, {})
            print("Building opencode …", flush=True)
            if subprocess.call(["go", "build", "-o", binary, "."], cwd=ROOT, env=env):
                return 1
        failed = []
        count = 0
        for backend in ("shared", "sqlite", "mysql"):
            if backend != "shared" and selection not in ("both", backend):
                continue
            group = [p for p in scripts if (p.name in STORAGE) == (backend != "shared")]
            if not group:
                continue
            with mysql_container(build) if backend == "mysql" else nullcontext() as mysql:
                for script in group:
                    count += 1
                    try:
                        passed = run_script(script, binary, caches, settings, backend, mysql)
                    except RuntimeError as err:
                        print(err, file=sys.stderr)
                        passed = False
                    if not passed:
                        failed.append(f"{script.name} [{backend}]")
                        if not args.keep_going:
                            break
            if failed and not args.keep_going:
                break
        if failed:
            print("Failed E2E scripts:", ", ".join(failed), file=sys.stderr)
            return 1
        print(f"Passed {len(scripts)} E2E scripts ({count} runs).")
        return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, RuntimeError, subprocess.SubprocessError) as err:
        sys.exit(f"E2E setup failed: {err}")
