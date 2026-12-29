"""Real Full binary serves and exports the exact built dashboard."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
from tempfile import TemporaryDirectory
from urllib.request import Request, urlopen
from urllib.parse import urlsplit
from urllib.error import HTTPError

binary, dist = map(Path, sys.argv[1:])
version = subprocess.run([str(binary.resolve()), "--json", "version"], capture_output=True, text=True, encoding="utf-8", check=True)
assert json.loads(version.stdout)["data"]["edition"] == "full"
with TemporaryDirectory() as tmp:
    target = Path(tmp) / "exported"
    exported = subprocess.run([str(binary.resolve()), "--json", "ui", "export", str(target)], capture_output=True, text=True, check=True)
    assert json.loads(exported.stdout)["state"] == "verified"
    originals = {p.relative_to(dist): p.read_bytes() for p in dist.rglob("*") if p.is_file()}
    exports = {p.relative_to(target): p.read_bytes() for p in target.rglob("*") if p.is_file()}
    assert exports == originals
    p = subprocess.Popen([str(binary.resolve()), "--json", "ui", "serve"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    try:
        ready = json.loads(p.stdout.readline())
        assert ready["data"]["kind"] == "ready"
        with urlopen(ready["data"]["url"], timeout=3) as response:
            assert response.read() == originals[Path("index.html")]
        asset = next(name for name in originals if name.suffix == ".js")
        with urlopen(ready["data"]["url"] + asset.as_posix(), timeout=3) as response:
            assert response.read() == originals[asset]
    finally:
        if os.name == "posix":
            p.send_signal(signal.SIGINT)
            out, err = p.communicate(timeout=5)
            assert p.returncode == 0, err
            assert json.loads(out)["data"]["kind"] == "summary"
        else:
            p.terminate()
            p.wait(timeout=5)
# Exercise the actual binary profile exchange even when Chrome is not available.
# Durable browser storage and acknowledgement are additionally tested by CDP.
if os.name == "posix":
    with TemporaryDirectory() as tmp:
        env = {**os.environ, "ZASHBOARD_CONFIG_DIR": str(Path(tmp).resolve() / "state"),
               "ZS_BOOTSTRAP_TOKEN": "synthetic-long-term-secret"}
        endpoint = "http://127.0.0.1:19999"
        subprocess.run([str(binary.resolve()), "profile", "add", "fixture", "--url", endpoint,
                        "--token-env", "ZS_BOOTSTRAP_TOKEN"], env=env, check=True, capture_output=True)
        p = subprocess.Popen([str(binary.resolve()), "--json", "--profile", "fixture", "ui", "serve"],
                             env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        try:
            ready = json.loads(p.stdout.readline())
            launch = urlsplit(ready["data"]["url"])
            assert ready["profile"] == "fixture" and env["ZS_BOOTSTRAP_TOKEN"] not in ready["data"]["url"]
            nonce = launch.fragment.removeprefix("zashboard-bootstrap=")
            assert len(nonce) == 64
            origin = f"{launch.scheme}://{launch.netloc}"
            def post(path, from_origin=origin, expected=200, session=None):
                req = Request(origin + path, data=json.dumps({"session": session} if session else {"nonce": nonce}).encode(),
                              headers={"Origin": from_origin, "Content-Type": "application/json"})
                try:
                    with urlopen(req, timeout=3) as response:
                        assert response.status == expected
                        return response.read()
                except HTTPError as error:
                    assert error.code == expected
                    assert env["ZS_BOOTSTRAP_TOKEN"].encode() not in error.read()
            post("/.zashboard/bootstrap", "http://foreign.invalid", 403)
            result = json.loads(post("/.zashboard/bootstrap"))
            session = result.pop("session")
            binding = result.pop("bindingId")
            assert len(binding) == 36
            assert len(session) == 64 and session != nonce
            assert result == {"id": "fixture", "url": endpoint, "secret": env["ZS_BOOTSTRAP_TOKEN"]}
            post("/.zashboard/bootstrap/resume", expected=403, session=session)
            post("/.zashboard/bootstrap", expected=409)
            post("/.zashboard/bootstrap/ack", expected=204)
            assert json.loads(post("/.zashboard/bootstrap/resume", session=session))["secret"] == env["ZS_BOOTSTRAP_TOKEN"]
            post("/.zashboard/bootstrap/resume", expected=403, session=nonce)
            assert json.loads(p.stdout.readline())["data"]["kind"] == "bootstrap_ack"
        finally:
            p.send_signal(signal.SIGINT)
            out, err = p.communicate(timeout=5)
            assert p.returncode == 0, err
            assert json.loads(out)["data"]["bootstrapAcknowledged"] is True
            assert env["ZS_BOOTSTRAP_TOKEN"] not in out + err
print("Full UI exact export, loopback serve, asset bytes, and one-time profile exchange verified")
