#!/usr/bin/env python3
"""Validate and render the maintained bilingual release streams, without publishing."""

import argparse
import datetime
import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
VERSION = r"(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)"
HEADER = re.compile(rf"## (?:\[({VERSION})\]\(([^)]+)\)|({VERSION})) \((\d{{4}}-\d{{2}}-\d{{2}})\)")
TAG = re.compile(rf"(recorder-v|v)({VERSION})")
COMPARE_ROOT = "https://github.com/Starfie1d1272/zashboard/compare/"
LANGUAGES = ("中文", "English")
CATEGORIES = (("新增功能", "功能变更", "问题修复", "说明"), ("Features", "Changes", "Bug fixes", "Notes"))


def version_key(version):
    return tuple(map(int, version.split(".")))


def git(*args):
    return subprocess.check_output(["git", "-C", str(ROOT), *args], text=True).strip()


def validate_body(body):
    """Return bilingual category/count parity; reject any ambiguous Markdown."""
    language = -1
    category = -1
    counts = [{}, {}]
    items = set()
    for line in body.splitlines():
        if not line.strip():
            continue
        if line.startswith("### "):
            if language + 1 >= len(LANGUAGES) or line[4:] != LANGUAGES[language + 1]:
                raise ValueError("expected exactly 中文, then English")
            language += 1
            category = -1
            items = set()
        elif line.startswith("#### "):
            if language < 0 or line[5:] not in CATEGORIES[language]:
                raise ValueError(f"unexpected category: {line}")
            index = CATEGORIES[language].index(line[5:])
            if index <= category:
                raise ValueError(f"duplicate or out-of-order category: {line}")
            category = index
            counts[language][category] = 0
        elif line.startswith("- ") and line[2:].strip() and category >= 0:
            if line in items or "Full Changelog" in line:
                raise ValueError("duplicate item or manually inserted compare link")
            items.add(line)
            counts[language][category] += 1
        else:
            raise ValueError(f"unexpected release note line: {line}")
    if language != 1 or not counts[0] or counts[0] != counts[1] or not all(counts[0].values()):
        raise ValueError("both languages need identical nonempty categories and item counts")


def read_entries(text, minimum):
    sections = re.split(r"(?m)^(?=## )", text)
    entries = {}
    previous = None
    for section in sections[1:]:
        header, _, body = section.partition("\n")
        match = HEADER.fullmatch(header)
        if not match:
            raise ValueError(f"invalid version heading: {header}")
        linked, compare, plain, date = match.groups()
        version = linked or plain
        if version_key(version) < minimum:
            continue  # Upstream entries predate the maintained format.
        if version in entries or (previous and version_key(version) >= version_key(previous)):
            raise ValueError(f"duplicate or out-of-order version: {version}")
        datetime.date.fromisoformat(date)
        if previous and date > entries[previous][1]:
            raise ValueError(f"out-of-order date: {version}")
        body = body.strip()
        validate_body(body)
        entries[version] = (compare, date, body)
        previous = version
    if not entries:
        raise ValueError("no maintained release notes")
    return entries


def validate_stream(prefix, entries, minimum, tags):
    missing = [v for v in tags if version_key(v) >= minimum and v not in entries]
    if missing:
        raise ValueError(f"missing tagged changelog entries: {', '.join(missing)}")
    newest = next(iter(entries))
    for version, (compare, _, _) in entries.items():
        if version not in tags and version != newest:
            raise ValueError(f"untagged historical version: {version}")
        prior = max((v for v in tags if version_key(v) < version_key(version)), key=version_key, default=None)
        expected = f"{COMPARE_ROOT}{prefix}{prior}...{prefix}{version}" if prior else None
        if compare != expected:
            raise ValueError(f"incorrect compare for {prefix}{version}; expected {expected or 'none'}")
        if prior:
            target = f"refs/tags/{prefix}{version}" if version in tags else "HEAD"
            git("merge-base", "--is-ancestor", f"refs/tags/{prefix}{prior}", target)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("check", "render", "release"))
    parser.add_argument("tag", help="exact dashboard vX.Y.Z or recorder-vX.Y.Z tag")
    args = parser.parse_args()
    match = TAG.fullmatch(args.tag)
    if not match:
        raise ValueError("invalid release tag")
    prefix, version = match.groups()
    path, minimum = ("CHANGELOG.md", (3, 31, 0)) if prefix == "v" else ("recorder/CHANGELOG.md", (1, 0, 0))
    entries = read_entries((ROOT / path).read_text(encoding="utf-8"), minimum)
    tags = [m.group(2) for tag in git("tag", "--list").splitlines() if (m := TAG.fullmatch(tag)) and m.group(1) == prefix]
    validate_stream(prefix, entries, minimum, tags)
    if version not in entries:
        raise ValueError(f"missing changelog section for {args.tag}")
    if args.mode in ("check", "release") and version != next(iter(entries)):
        raise ValueError("version does not match newest changelog section")
    if args.mode == "release" and (version not in tags or git("rev-parse", f"refs/tags/{args.tag}^{{commit}}") != git("rev-parse", "HEAD")):
        raise ValueError("release requires the exact checked-out tag")
    if args.mode != "check":
        compare, _, body = entries[version]
        print(body + (f"\n\n**Full Changelog**: [{compare.removeprefix(COMPARE_ROOT)}]({compare})" if compare else ""))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.CalledProcessError) as exc:
        raise SystemExit(f"release notes: {exc}") from exc
