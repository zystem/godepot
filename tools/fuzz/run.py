#!/usr/bin/env python3
"""Runs every fuzz target of the repository for a time each, and writes the result as JUnit XML.

  python3 -I tools/fuzz/run.py --time 30s --junit fuzz.xml --out fuzz-out

The targets are the `func FuzzXxx(f *testing.F)` of the `_test.go` files; each is run alone with `go test -fuzz`
(Go runs one target at a time). A target that finds a failing input is a failure: the input Go wrote to
`testdata/fuzz/<target>/` is copied into --out, with the output of the run, and is the regression input to commit
with the fix. The corpus that Go keeps in the build cache is copied into --out too, so a long run keeps what it learned.
The exit code is the verdict; a missing or unclosed result file is a failure as well.
"""
import argparse
import re
import shutil
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
TARGET = re.compile(r"^func (Fuzz[A-Za-z0-9_]*)\(\w+ \*testing\.F\)", re.M)


def targets() -> list[tuple[str, str]]:
    """(package directory relative to the repository, target name), in order."""
    found = []
    for path in sorted(REPO.rglob("*_test.go")):
        if ".git" in path.parts:
            continue
        for name in TARGET.findall(path.read_text(encoding="utf-8")):
            found.append((str(path.parent.relative_to(REPO)), name))
    return found


def run_target(pkg: str, name: str, fuzztime: str, out: Path) -> tuple[bool, float, str]:
    started = time.monotonic()
    p = subprocess.run(
        ["go", "test", f"./{pkg}", "-run", "^$", "-fuzz", f"^{name}$", "-fuzztime", fuzztime],
        cwd=REPO, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace",
    )
    took = time.monotonic() - started
    if p.returncode == 0:
        return True, took, ""
    # the failing input is in testdata/fuzz/<target>/ of the package; keep it with the log
    dest = out / "crashes" / pkg.replace("/", "_") / name
    dest.mkdir(parents=True, exist_ok=True)
    (dest / "output.txt").write_text(p.stdout, encoding="utf-8")
    saved = REPO / pkg / "testdata" / "fuzz" / name
    if saved.is_dir():
        shutil.copytree(saved, dest / "inputs", dirs_exist_ok=True)
    return False, took, p.stdout[-4000:]


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--time", default="30s", help="fuzz time for each target (a Go duration)")
    ap.add_argument("--junit", required=True, help="the result file")
    ap.add_argument("--out", required=True, help="where the crashes and the corpus are kept")
    ap.add_argument("--only", default="", help="run the targets whose name contains this")
    args = ap.parse_args()
    if not re.fullmatch(r"[0-9]+[smh]|[0-9]+x", args.time):
        print(f"--time {args.time!r}: a number and s, m or h (or x for a count of runs)", file=sys.stderr)
        return 2
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    chosen = [t for t in targets() if args.only in t[1]]
    if not chosen:
        print("no fuzz target found", file=sys.stderr)
        return 1
    suite = ET.Element("testsuite", name="fuzz", tests=str(len(chosen)))
    failures = 0
    for pkg, name in chosen:
        ok, took, text = run_target(pkg, name, args.time, out)
        print(f"{'ok  ' if ok else 'FAIL'} {pkg} {name} ({took:.0f}s)", flush=True)
        case = ET.SubElement(suite, "testcase", classname=pkg, name=name, time=f"{took:.1f}")
        if not ok:
            failures += 1
            ET.SubElement(case, "failure", message="a failing input was found").text = text
    suite.set("failures", str(failures))
    ET.ElementTree(suite).write(args.junit, encoding="utf-8", xml_declaration=True)
    cache = subprocess.run(["go", "env", "GOCACHE"], cwd=REPO, stdout=subprocess.PIPE, text=True, check=True).stdout.strip()
    if (Path(cache) / "fuzz").is_dir():
        shutil.copytree(Path(cache) / "fuzz", out / "corpus", dirs_exist_ok=True)
    print(f"{len(chosen)} targets, {failures} failed, {args.time} each")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
