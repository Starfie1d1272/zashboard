"""Real Full binary serves and exports the exact built dashboard."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
from tempfile import TemporaryDirectory
from urllib.request import urlopen

binary, dist = map(Path, sys.argv[1:])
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
print("Full UI exact export, loopback serve, and asset bytes verified")
