"""Manifest of the exact Lite and Full assets written by the release build."""
import hashlib
import json
from pathlib import Path

version = json.loads(Path("package.json").read_text())["version"]
commit = Path("dashboard-source.sha").read_text().strip()
assets = []
for file in sorted([*Path(".").glob("dist*.zip"), *Path(".").glob("zashboard-full-*")]):
    assets.append({
        "name": file.name,
        "edition": "full" if file.name.startswith("zashboard-full-") else "lite",
        "bytes": file.stat().st_size,
        "sha256": hashlib.file_digest(file.open("rb"), "sha256").hexdigest(),
    })
print(json.dumps({"version": version, "commit": commit, "fullFontMode": "none", "assets": assets}, indent=2))
