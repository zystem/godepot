#!/usr/bin/env python3
"""Puts the provenance bundle of the files into dist/ as the release asset `godepot_VER.intoto.jsonl`.

  bundle.py VER BUNDLE DIST

BUNDLE is the file that actions/attest-build-provenance wrote (its `bundle-path`). A release asset with the suffix `.intoto.jsonl` is where a consumer (and the
OpenSSF Scorecard check Signed-Releases) looks for the provenance. The file must be JSON lines with at least one line, each an object, or the release stops.
"""
import json
import re
import shutil
import sys
from pathlib import Path


def main(argv: list[str]) -> int:
    if len(argv) != 4 or not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?", argv[1]):
        print("usage: bundle.py VERSION BUNDLE DIST", file=sys.stderr)
        return 2
    ver, src, dist = argv[1], Path(argv[2]), Path(argv[3])
    lines = [l for l in src.read_text(encoding="utf-8").splitlines() if l.strip()]
    if not lines or not all(isinstance(json.loads(l), dict) for l in lines):
        print(f"{src}: not JSON lines of objects, or empty", file=sys.stderr)
        return 1
    dist.mkdir(parents=True, exist_ok=True)
    out = dist / f"godepot_{ver}.intoto.jsonl"
    shutil.copyfile(src, out)
    print(f"{out}: {len(lines)} attestation(s)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
