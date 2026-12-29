"""Create one deterministic compressed dashboard archive from a built Lite dist."""
import sys
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

source = Path(sys.argv[1]).resolve()
output = Path(sys.argv[2]).resolve()
if not (source / "index.html").is_file():
    raise SystemExit("Build the Lite dashboard first")
with ZipFile(output, "w", compression=ZIP_DEFLATED, compresslevel=9) as archive:
    for path in sorted(source.rglob("*")):
        if path.is_symlink():
            raise SystemExit("Dashboard assets cannot be symlinks")
        if path.is_file():
            name = path.relative_to(source).as_posix()
            if path.stat().st_size > 32 << 20:
                raise SystemExit(f"Embedded file exceeds serve limit: {name}")
            entry = ZipInfo(name, (1980, 1, 1, 0, 0, 0))
            entry.external_attr = 0o100644 << 16
            archive.writestr(entry, path.read_bytes(), compress_type=ZIP_DEFLATED, compresslevel=9)
