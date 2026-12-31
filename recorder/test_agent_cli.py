"""Terminal-only integration using an isolated fake controller, never a real service."""
import datetime
import hashlib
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
integrated = "--history" in sys.argv[2:]
prefix = [binary, "--json", "history"] if integrated else [binary]
unhealthy_code = 4 if integrated else 3

def command(*args):
    return prefix + [arg for arg in args if not (integrated and arg == "--json")]

def payload(stdout, args):
    if not integrated:
        return stdout
    if args[0] == "query" and "--all" in args:
        envelopes = [json.loads(line) for line in stdout.splitlines()]
        assert envelopes and envelopes[-1]["data"]["kind"] == "summary"
        assert all(x["schemaVersion"] == 1 and x["operation"] == "history query" for x in envelopes)
        rows = [x["data"]["sample"] for x in envelopes[:-1]]
        assert envelopes[-1]["data"]["samples"] == len(rows)
        return "\n".join(json.dumps(row) for row in rows)
    result = json.loads(stdout)
    assert result["schemaVersion"] == 1
    data = result.get("data", {})
    if "help" in data:
        return data["help"]
    if "output" in data:
        return data["output"]
    return json.dumps(data)

target = "https://fixture.invalid/"
secret = "fixture-controller-secret"
at = datetime.datetime.now(datetime.timezone.utc).isoformat()
proxy = {"name": "node", "type": "ss", "history": [{"time": at, "delay": 20}], "testUrl": target}
responses = {
    "/version": {"version": "fixture", "meta": True},
    "/proxies": {"proxies": {"node": proxy}},
    "/providers/proxies": {"providers": {"airport": {"proxies": [proxy], "testUrl": target}}},
    "/connections": {"connections": [{
        "id": "fixture-connection", "start": at, "chains": ["node", "AI"],
        "providerChains": ["airport", ""], "upload": 10, "download": 20,
        "rule": "MATCH", "metadata": {"host": "fixture.invalid"}
    }]},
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
        p = subprocess.run(command(*args), capture_output=True, text=True, env=env, timeout=15)
        assert p.returncode == code, (args[0], p.returncode, p.stderr)
        assert secret not in p.stdout + p.stderr
        return payload(p.stdout, args)

    assert "diagnose" in run("--help")
    assert json.loads(run("version", "--json"))["protocolVersion"] == 1
    run("init", "--config", config, "--listen", f"127.0.0.1:{port}", "--interval", "1", "--budget", "1048576")
    run("add", "--config", config, "--id", "fixture", "--url",
        f"http://127.0.0.1:{server.server_port}", "--secret-env", "FIXTURE_CONTROLLER_SECRET", "--connections")
    assert json.loads(run("config", "list", "--config", config))["backends"][0]["id"] == "fixture"
    assert json.loads(run("config", "set", "--config", config, "--interval", "1"))["changed"] is False
    if integrated:
        concise = subprocess.run(command("status","--help"),capture_output=True,text=True,env=env,check=True)
        help_text = json.loads(concise.stdout)["data"]["help"]
        assert "--id" in help_text and "--url" in help_text and "--connections" not in help_text
        raw_pair = subprocess.run(command("pair","--config",config,"--id","fixture","--origin","http://127.0.0.1:12345"),capture_output=True,text=True,env=env)
        assert raw_pair.returncode==2 and secret not in raw_pair.stdout+raw_pair.stderr
        pair = subprocess.run(command("pair","--config",config,"--id","fixture","--origin","http://127.0.0.1:12345","--managed-link"),capture_output=True,text=True,env=env,check=True)
        receipt=json.loads(pair.stdout)
        assert receipt["state"]=="accepted" and "#recorderPair=" in receipt["data"]["url"] and len(receipt["data"]["requestId"])==43
        assert secret not in pair.stdout+pair.stderr
        pending=subprocess.run(command("pair-status","--config",config,"--id","fixture","--request-id",receipt["data"]["requestId"]),capture_output=True,text=True,env=env)
        state=json.loads(pending.stdout)
        assert pending.returncode==4 and state["state"]=="unknown" and state["data"]["state"]=="issued"
        cancelled = subprocess.run(command("pair-cancel", "--config", config, "--id", "fixture", "--request-id", receipt["data"]["requestId"]), capture_output=True, text=True, env=env, check=True)
        cancellation = json.loads(cancelled.stdout)
        assert cancellation["state"] == "verified" and cancellation["data"]["state"] == "cancelled"
        assert cancellation["data"]["credentialsMayHaveBeenIssued"] is False
        cancelled_status = subprocess.run(command("pair-status", "--config", config, "--id", "fixture", "--request-id", receipt["data"]["requestId"]), capture_output=True, text=True, env=env)
        assert cancelled_status.returncode == 1 and json.loads(cancelled_status.stdout)["error"]["code"] == "pairing_cancelled"
    process = subprocess.Popen(command("serve", "--config", config), env=env,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(100):
            p = subprocess.run(command("status", "--config", config), capture_output=True,
                               text=True, env=env, timeout=15)
            if p.returncode == 0:
                assert json.loads(payload(p.stdout, ["status"]))["healthy"]
                break
            assert p.returncode == unhealthy_code, p.stderr
            time.sleep(0.1)
        else:
            raise AssertionError("fixture Recorder never became healthy")
        scope = ("--config", config, "--id", "fixture")
        assert json.loads(run("capabilities", *scope))["backendId"] == "fixture"
        assert json.loads(run("overview", *scope))
        begin = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=5)).isoformat()
        end = datetime.datetime.now(datetime.timezone.utc).isoformat()
        result = json.loads(run("query", *scope, "--aggregate", "--from", begin, "--to", end))
        assert result["samples"] >= 1 and result["storageError"] is False, result
        assert result["routes"][0]["node"] == "node" and result["routes"][0]["provider"] == "airport", result
        diagnostic = json.loads(run("diagnose", *scope, "--provider", "airport", "--target", target))
        assert diagnostic["classification"] == "all_members_passed_this_target", diagnostic
        rows = [json.loads(line) for line in run("query", *scope, "--all", "--limit", "1").splitlines()]
        assert rows and len({row["id"] for row in rows}) == len(rows)
        assert any(row["kind"] == "health" for row in rows)
        assert json.loads(run("doctor", *scope))["healthy"]
        # Two bounded, different Controller snapshots force a size rollover
        # while retaining both. Query the same chosen connection across files.
        for generation in (1, 2):
            responses["/connections"] = {"connections": [{
                "id": f"bulk-{i}", "start": at, "chains": ["node", "AI"],
                "providerChains": ["airport", ""], "upload": generation * 10,
                "download": generation * 20, "rule": "MATCH",
                "metadata": {"processPath": "".join(hashlib.sha256(
                    f"{generation}:{i}:{j}".encode()).hexdigest() for j in range(32))}
            } for i in range(128)]}
            for _ in range(30):
                current = json.loads(run("query", *scope, "--kind", "connection",
                                         "--connectionId", "bulk-0", "--limit", "10"))
                if any(row["data"]["upload"] == generation * 10 for row in current["events"]):
                    break
                time.sleep(0.1)
            else:
                raise AssertionError("bulk fixture generation not collected")
        assert {row["data"]["upload"] for row in current["events"]} == {10, 20}
        end = datetime.datetime.now(datetime.timezone.utc).isoformat()
        result = json.loads(run("query", *scope, "--aggregate", "--from", begin, "--to", end,
                                "--connectionId", "bulk-0"))
        assert result["samples"] == 2 and result["storageError"] is False, result
        assert result["routes"][0]["observedDeltaDownloadBytes"] == 20, result
    finally:
        process.terminate()
        process.wait(timeout=15)
    assert not json.loads(run("status", "--config", config, code=unhealthy_code))["healthy"]
    check = json.loads(run("verify", *scope))
    assert check["state"] == "verified" and check["rows"] >= len(rows) and check["segments"] >= 2
    assert not json.loads(run("migration-check", *scope))["migrationRequired"]
    exported = str(Path(tmp) / "export.jsonl")
    run("export-legacy", *scope, "--output", exported)
    assert len(Path(exported).read_text().splitlines()) == check["rows"]
    print(f"native CLI fixture passed: {len(rows)} paginated events; {check['rows']} verified/exported rows")
server.shutdown()
