"""Opt-in real Mihomo node request fixture; loopback HTTP origin and two proxies only."""
from __future__ import annotations

import hashlib
import http.server
import json
import os
from pathlib import Path
import select
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time

BINARY, CORE = map(lambda v: Path(v).resolve(), sys.argv[1:])
PAYLOAD = b"neutral loopback node request\n" * 4096
SHA = hashlib.sha256(PAYLOAD).hexdigest()
counts = {"a": 0, "b": 0}
errors: list[str] = []


class Origin(http.server.BaseHTTPRequestHandler):
    def respond(self, body: bool):
        if self.headers.get("Authorization") or self.headers.get("Proxy-Authorization"):
            errors.append("proxy credential reached the origin")
        time.sleep(0.15)  # fixture only: make an actual connection sample observable
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", "/fixture")
            self.end_headers()
            return
        if self.path == "/not-found":
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(PAYLOAD)))
        self.send_header("Content-Type", "application/octet-stream")
        self.end_headers()
        if body:
            try:
                self.wfile.write(PAYLOAD)
            except (BrokenPipeError, ConnectionResetError):
                pass  # a deliberately constrained download aborts

    def do_GET(self):
        self.respond(True)

    def do_HEAD(self):
        self.respond(False)

    def log_message(self, *_):
        pass


class Proxy(socketserver.StreamRequestHandler):
    def handle(self):
        first = self.rfile.readline(4096).decode("ascii").strip()
        if not first:
            return
        method, target, _ = first.split(" ")
        while self.rfile.readline(4096) not in (b"\r\n", b"\n", b""):
            pass
        # Never connect to anything except the neutral local fixture.
        if method != "CONNECT" or target != f"127.0.0.1:{origin.server_port}":
            errors.append("unexpected upstream destination")
            self.connection.sendall(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
            return
        counts[self.server.label] += 1
        try:
            with socket.create_connection(("127.0.0.1", origin.server_port), timeout=4) as upstream:
                self.connection.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                for stream in (upstream, self.connection):
                    stream.settimeout(8)
                while True:
                    ready, _, _ = select.select([upstream, self.connection], [], [], 8)
                    if not ready:
                        return
                    for stream in ready:
                        data = stream.recv(65536)
                        if not data:
                            return
                        (upstream if stream is self.connection else self.connection).sendall(data)
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            pass  # request cancellation is part of the fixture


class ProxyServer(socketserver.ThreadingTCPServer):
    daemon_threads = True
    allow_reuse_address = True


origin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Origin)
servers = [origin]
for label in ("a", "b"):
    proxy = ProxyServer(("127.0.0.1", 0), Proxy)
    proxy.label = label
    servers.append(proxy)
for server in servers:
    threading.Thread(target=server.serve_forever, daemon=True).start()


def node(name, server):
    return {"name": name, "type": "http", "server": "127.0.0.1", "port": server.server_address[1]}


try:
    with tempfile.TemporaryDirectory(prefix="zashboard-node-fixture-") as temp:
        root = Path(temp).resolve()
        # Windows production CLI requires a real LocalAppData private path.
        state_parent = Path(os.environ["LOCALAPPDATA"]) if os.name == "nt" else root
        with tempfile.TemporaryDirectory(prefix="zashboard-node-state-parent-", dir=state_parent) as sp:
            state = Path(sp).resolve() / "private"
            # On Windows the CLI must create the private leaf itself.
            if os.name == "nt":
                state = Path(sp).resolve()
                state.rmdir()
            config = root / "config.yaml"
            cache = root / "cached.yaml"
            cache.write_text(json.dumps({"proxies": [node("cached-a", servers[1]), node("cached-b", servers[2]), {**node("chained", servers[2]), "dialer-proxy": "other-dialer"}]}), encoding="utf-8")
            config.write_text(json.dumps({"proxies": [node("inline-a", servers[1]), node("inline-b", servers[2])],
                "proxy-providers": {"cached": {"type": "file", "path": "cached.yaml", "health-check": {"enable": True, "url": "http://127.0.0.1:1/forbidden"}}}}), encoding="utf-8")
            original = config.read_bytes(), cache.read_bytes()
            env = {**os.environ, "ZASHBOARD_CONFIG_DIR": str(state), "ZASHBOARD_FEEDBACK_HINT": "0"}
            def run(command, node_name, target="/fixture", *extra, success=True):
                url = f"http://127.0.0.1:{origin.server_port}{target}"
                args = [str(BINARY), "--json", "network", command, "--node", node_name,
                        "--url", url, "--config", str(config), "--mihomo", str(CORE),
                        "--request-timeout", "20s", *extra]
                completed = subprocess.run(args, env=env, text=True, encoding="utf-8", capture_output=True, timeout=40)
                data = json.loads(completed.stdout)
                assert (completed.returncode == 0) is success, data
                assert not list(state.glob("node-request-*")), "temporary core directory retained"
                assert (config.read_bytes(), cache.read_bytes()) == original, "source modified"
                return data
            result = run("request", "inline-a")
            data = result["data"]
            assert data["httpStatus"] == 200 and data["sha256"] == SHA
            assert data["body"].encode() == PAYLOAD and data["routeEvidence"] == "observed", data
            output = root / "payload.bin"
            result = run("download", "cached-b", "/fixture", "--provider", "cached", "--output", str(output))
            assert result["data"]["routeEvidence"] == "observed", result
            assert hashlib.sha256(output.read_bytes()).hexdigest() == SHA
            count_before = counts.copy()
            result = run("request", "chained", "/fixture", "--provider", "cached", success=False)
            assert counts == count_before, result
            result = run("download", "cached-b", "/fixture", "--provider", "cached", "--output", str(output), success=False)
            assert result["error"]["code"] == "output_exists" and counts == count_before
            limited = root / "limited.bin"
            run("download", "inline-a", "/fixture", "--output", str(limited), "--max-bytes", "10", success=False)
            assert not limited.exists()
            missing = root / "missing.bin"
            run("download", "cached-a", "/not-found", "--provider", "cached", "--output", str(missing), success=False)
            assert not missing.exists()
            result = run("request", "inline-b", "/fixture", "--method", "HEAD")
            assert result["data"]["httpStatus"] == 200 and result["data"]["bytes"] == 0
            result = run("request", "inline-a", "/redirect", "--follow")
            assert result["data"]["requests"] == 2 and result["data"]["sha256"] == SHA
            assert not list(root.glob(".zashboard-download-*")), "partial download retained"
            assert not errors, errors
            print("Actual Mihomo selected inline/cached nodes, response SHA, chain evidence, HEAD/redirect, no overwrite/half-file, cleanup: PASS", counts)
finally:
    for server in servers:
        server.shutdown()
        server.server_close()
