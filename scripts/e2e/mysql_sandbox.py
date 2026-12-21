"""One disposable local MySQL server per E2E run, one database per script."""
from contextlib import contextmanager
import os
from pathlib import Path
import secrets
import signal
import subprocess
import time


class MySQL:
    def __init__(self, container):
        self.container = container
        self.port = None

    def query(self, sql, database=None):
        # The root credential stays inside the container. Use TCP so the
        # entrypoint's temporary socket-only initialization server can't pass.
        cmd = ["docker", "exec", "-i", self.container, "sh", "-c",
               'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -h127.0.0.1 -uroot -BN "$@"', "mysql"]
        if database:
            cmd.append(database)
        return subprocess.check_output(cmd, input=sql, text=True, stderr=subprocess.PIPE,
                                       timeout=15).strip()

    def wait_ready(self):
        address = subprocess.check_output(
            ["docker", "port", self.container, "3306/tcp"], text=True).strip()
        host, port = address.rsplit(":", 1)
        if host != "127.0.0.1" or not port.isdigit() or port in ("3306", "3307"):
            raise RuntimeError(f"Unexpected MySQL port mapping {address}")
        self.port = port
        print(f"MySQL E2E container {self.container[:12]} on {address}", flush=True)
        for _ in range(90):
            try:
                if self.query("SELECT 1") == "1":
                    return
            except subprocess.CalledProcessError:
                pass
            time.sleep(1)
        raise RuntimeError("MySQL E2E container did not become ready within 90s")

    def database(self):
        # Never use an inherited DSN. Some integration tests drop tables.
        name = "e2e" + secrets.token_hex(8)
        password = secrets.token_hex(16)
        self.query(f"CREATE DATABASE {name}; CREATE USER '{name}'@'%' IDENTIFIED BY '{password}'; "
                   f"GRANT ALL ON {name}.* TO '{name}'@'%';")
        dsn = f"{name}:{password}@tcp(127.0.0.1:{self.port})/{name}?parseTime=true&multiStatements=true"
        return name, dsn

    def verify(self, name, script):
        # A dropped env override or SQLite fallback must fail the MySQL pass.
        try:
            if self.query("SELECT EXISTS(SELECT 1 FROM goose_db_version WHERE version_id > 0)", name) != "1":
                raise RuntimeError("missing MySQL migrations")
            if script == "serve_sigterm.sh":
                status = self.query("SELECT status FROM flow_states WHERE step_id='probe'", name)
                if status != "running":
                    raise RuntimeError(f"interrupted MySQL flow status was {status!r}")
            if script in {"attachments.sh", "grep.sh", "deferred_tools_native.sh", "mcp_composition.sh",
                          "background.sh", "inference_payloads.sh"} and self.query("SELECT EXISTS(SELECT 1 FROM messages)", name) != "1":
                raise RuntimeError("no persisted MySQL messages")
        except subprocess.CalledProcessError as exc:
            raise RuntimeError(f"MySQL storage check failed for {script}: {exc.stderr.strip()}") from exc
        print(f"PASS MySQL storage verified for {script}", flush=True)


@contextmanager
def mysql_container(build):
    # Track exactly this run's ID even if the CLI is interrupted during startup.
    cid = Path(build) / "mysql.cid"

    def interrupt(signum, frame):
        raise SystemExit(128 + signum)

    container = None
    previous = signal.signal(signal.SIGTERM, interrupt)
    try:
        subprocess.run([
            "docker", "run", "--detach", "--cidfile", str(cid), "--label", "opencode.e2e=mysql",
            "--publish", "127.0.0.1::3306", "--tmpfs", "/var/lib/mysql",
            "--env", "MYSQL_ROOT_PASSWORD", "mysql:8.0.39",
            "--character-set-server=utf8mb4", "--collation-server=utf8mb4_unicode_ci",
            "--log-bin-trust-function-creators=1", "--skip-log-bin",
        ], env=dict(os.environ, MYSQL_ROOT_PASSWORD=secrets.token_hex(24)),
           stdout=subprocess.DEVNULL, check=True)
        container = cid.read_text().strip()
        server = MySQL(container)
        server.wait_ready()
        yield server
    finally:
        signal.signal(signal.SIGTERM, previous)
        if container is None and cid.exists():
            container = cid.read_text().strip()
        if container:
            subprocess.run(["docker", "rm", "-f", "-v", container],
                           check=True, stdout=subprocess.DEVNULL, timeout=30)
            print("Removed MySQL E2E container.", flush=True)
