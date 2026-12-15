#!/usr/bin/env python3
"""The files of a release: package.py VERSION DIR puts godepot_VERSION_linux_{amd64,arm64}.tar.gz (the program and LICENSE) and checksums.txt in DIR.
The same commit and Go give the same bytes: the times in the archives are that of the commit, the owner is 0, the order is by name, and the gzip header has no name and no time.
No shell is used; Python writes the archives and the sums itself, and only `git` and `go` are run.
"""
import gzip
import hashlib
import io
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
ARCHES = ("amd64", "arm64")
VERSION = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$")


def commit_time() -> int:
    out = subprocess.run(["git", "log", "-1", "--format=%ct"], cwd=REPO, check=True, stdout=subprocess.PIPE).stdout
    return int(out.decode().strip())


def build(version: str, arch: str, out: Path) -> None:
    env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch}
    subprocess.run(["go", "build", "-trimpath", f"-ldflags=-s -w -X main.version={version}", "-o", str(out), "./cmd/godepot"], cwd=REPO, env=env, check=True)
    out.chmod(0o755)


def archive(files: list[tuple[str, Path, int]], at: int) -> bytes:
    """A tar of the files in the order of their names, then gzip with no name and no time. files: (name in the archive, path, mode)."""
    raw = io.BytesIO()
    with tarfile.open(fileobj=raw, mode="w", format=tarfile.GNU_FORMAT) as tar:
        for name, path, mode in sorted(files):
            info = tarfile.TarInfo(name)
            info.size, info.mtime, info.mode = path.stat().st_size, at, mode
            info.uid = info.gid = 0
            info.uname = info.gname = ""
            with open(path, "rb") as f:
                tar.addfile(info, f)
    packed = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=packed, compresslevel=6, mtime=0) as z:
        z.write(raw.getvalue())
    return packed.getvalue()


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print("usage: package.py VERSION DIR", file=sys.stderr)
        return 2
    version, out = argv[1], Path(argv[2])
    if not VERSION.match(version):
        print(f"package.py: {version!r} is not a version", file=sys.stderr)
        return 2
    at = commit_time()
    out.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        # Both programs are built before anything is written to DIR: when DIR is inside the checkout, a file there makes Go stamp the next program as built from a changed tree ("+dirty"), and it is
        # then not the program that the tag builds. 0.7.1 was released so (its arm64).
        for arch in ARCHES:
            (work / arch).mkdir()
            build(version, arch, work / arch / "godepot")
            shutil.copyfile(REPO / "LICENSE", work / arch / "LICENSE")
        sums = []
        for arch in ARCHES:
            name = f"godepot_{version}_linux_{arch}.tar.gz"
            data = archive([("LICENSE", work / arch / "LICENSE", 0o644), ("godepot", work / arch / "godepot", 0o755)], at)
            (out / name).write_bytes(data)
            sums.append(f"{hashlib.sha256(data).hexdigest()}  {name}\n")
    (out / "checksums.txt").write_text("".join(sums))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
