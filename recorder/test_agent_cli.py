"""Terminal-only integration using an isolated fake controller, never a real service."""
import datetime
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time

binary = str(Path(sys.argv[1]).resolve())
target = "https://fixture.invalid/"
secret = "fixture-controller-secret"
at = datetime.datetime.now(datetime.timezone.utc).isoformat()
proxy = {"name": "node", "type": "ss", "history": [{"time": at, "delay": 20}], "testUrl": target}
responses = {
    "/version": {"version": "fixture", "meta": True},
    "/proxies": {"proxies": {"node": proxy}},
    "/providers/proxies": {"providers": {"airport": {"proxies": [proxy], "testUrl": target}}},
    "/connections": {"connections": []},
}

class Controller(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.headers.get("Authorization") != f"Bearer {secret}" or self.path not in responses:
            self.send_error(401)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(responses[self.path]).encode())

    def log_message(self, *args):
        pass

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Controller)
thread = threading.Thread(target=server.serve_forever, daemon=True)
thread.start()
with tempfile.TemporaryDirectory(prefix="recorder-cli-fixture-") as tmp:
    config = str(Path(tmp) / "config.json")
    env = dict(os.environ, FIXTURE_CONTROLLER_SECRET=secret)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]

    def run(*args, code=0):
        p = subprocess.run([binary, *args], capture_output=True, text=True, env=env, timeout=15)
        assert p.returncode == code, (args[0], p.returncode, p.stderr)
        assert secret not in p.stdout + p.stderr
        return p.stdout

    assert "diagnose" in run("--help")
    assert json.loads(run("version", "--json"))["protocolVersion"] == 1
    run("init", "--config", config, "--listen", f"127.0.0.1:{port}", "--interval", "1")
    run("add", "--config", config, "--id", "fixture", "--url",
        f"http://127.0.0.1:{server.server_port}", "--secret-env", "FIXTURE_CONTROLLER_SECRET", "--connections")
    assert json.loads(run("config", "list", "--config", config))["backends"][0]["id"] == "fixture"
    assert json.loads(run("config", "set", "--config", config, "--interval", "1"))["changed"] is False
    process = subprocess.Popen([binary, "serve", "--config", config], env=env,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(100):
            p = subprocess.run([binary, "status", "--config", config], capture_output=True,
                               text=True, env=env, timeout=15)
            if p.returncode == 0:
                assert json.loads(p.stdout)["healthy"]
                break
            assert p.returncode == 3, p.stderr
            time.sleep(0.1)
        else:
            raise AssertionError("fixture Recorder never became healthy")
        scope = ("--config", config, "--id", "fixture")
        assert json.loads(run("capabilities", *scope))["backendId"] == "fixture"
        assert json.loads(run("overview", *scope))
        diagnostic = json.loads(run("diagnose", *scope, "--provider", "airport", "--target", target))
        assert diagnostic["classification"] == "all_members_passed_this_target", diagnostic
        rows = [json.loads(line) for line in run("query", *scope, "--all", "--limit", "1").splitlines()]
        assert rows and len({row["id"] for row in rows}) == len(rows)
        assert any(row["kind"] == "health" for row in rows)
        assert json.loads(run("doctor", *scope))["healthy"]
    finally:
        process.terminate()
        process.wait(timeout=15)
    assert not json.loads(run("status", "--config", config, code=3))["healthy"]
    check = json.loads(run("verify", *scope))
    assert check["state"] == "verified" and check["rows"] >= len(rows)
    assert not json.loads(run("migration-check", *scope))["migrationRequired"]
    exported = str(Path(tmp) / "export.jsonl")
    run("export-legacy", *scope, "--output", exported)
    assert len(Path(exported).read_text().splitlines()) == check["rows"]
    print(f"native CLI fixture passed: {len(rows)} paginated events; {check['rows']} verified/exported rows")
server.shutdown()
