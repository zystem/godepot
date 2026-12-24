#!/usr/bin/env python3
"""The one entry point of the fuzzing of godepot: every `func FuzzXxx(f *testing.F)` of the repository, one after the other.

  python3 -I tools/fuzz.py --seconds N --corpus DIR --crashes DIR [--cache DIR] --junit FILE

N seconds are divided equally among the targets (the targets are found by tools/fuzz/run.py, which stays behind this script).
  --corpus DIR   a folder that outlives the run; DIR/<target>/ is the corpus that Go's fuzzer keeps for the target (its fuzz cache is pointed there with -test.fuzzcachedir).
                 The seed corpus of the repository (f.Add and testdata/fuzz/<Name>) is read by Go itself, so nothing is copied in. Go has no merge of a corpus (libFuzzer's -merge=1): it keeps only inputs
                 that reach new code, so the corpus grows with the code that is found, not with the time.
  --cache DIR    a folder that the runner gives, which outlives the run but may be wiped at any time: Go's build cache (GOCACHE=DIR/go-build), its module cache (GOMODCACHE=DIR/go-mod, with -modcacherw so it can be wiped) and a toolchain that go.mod asks for go there and
                 nowhere else. The corpus is never kept in it (that is --corpus). A relative path is made absolute first (Go refuses a relative GOMODCACHE). A wiped cache only makes the next run slower.
                 Left out, Go uses its own default folders.
  --crashes DIR  each failing input goes to DIR/<target>/ with the output of the run. The saved crashes and the seeds of the repository are replayed first; one that fails is a failure too.
  --junit FILE   one test case for each target with the properties seconds_requested, seconds_measured, execs, corpus_files.
The exit code is 0 only when no target failed and each one measured at least 90 % of its seconds. `go mod download` runs before the fuzzing; the fuzzing itself needs no network, no secret, no token.
<target> is the package directory with "/" as "_", a dot, and the name of the target.
"""
import argparse
import importlib.util
import os
import re
import shutil
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
# `go test -fuzz` prints the time as a Go duration: 59s, then 1m0s, 1m3s, and 1h0m0s after an hour.
PROGRESS = re.compile(r"fuzz: elapsed: (?:(\d+)h)?(?:(\d+)m)?(\d+)s, execs: (\d+)")
ENOUGH = 0.9


def load_targets():
    """(package directory, name) of every fuzz target, found by tools/fuzz/run.py."""
    spec = importlib.util.spec_from_file_location("fuzz_run", REPO / "tools" / "fuzz" / "run.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.targets()


def target_dir(pkg: str, name: str) -> str:
    return f"{pkg.replace('/', '_')}.{name}"


def progress(output: str) -> tuple[int, int]:
    """(seconds, execs) of the last progress line of `go test -fuzz`, or (0, 0) when there is none."""
    found = PROGRESS.findall(output)
    if not found:
        return 0, 0
    hours, minutes, seconds, execs = found[-1]
    return int(hours or 0) * 3600 + int(minutes or 0) * 60 + int(seconds), int(execs)


def plan(seconds: int, count: int) -> int:
    """The seconds of each target; an error when there are not enough for one second each."""
    if count == 0:
        raise ValueError("no fuzz target found")
    each = seconds // count
    if each < 1:
        raise ValueError(f"{seconds} seconds are not enough for {count} targets")
    return each


CACHE: Path | None = None  # set by main from --cache


def go_env(cache: Path | None) -> dict | None:
    """The environment of `go`: with a cache folder, GOCACHE and GOMODCACHE are under it (as absolute paths); None keeps the environment as it is."""
    if cache is None:
        return None
    cache = cache.resolve()
    flags = (os.environ.get("GOFLAGS", "") + " -modcacherw").strip()  # the module cache stays writable, so that a runner can wipe it
    return {**os.environ, "GOCACHE": str(cache / "go-build"), "GOMODCACHE": str(cache / "go-mod"), "GOFLAGS": flags}


def go(args: list[str], **kw) -> subprocess.CompletedProcess:
    return subprocess.run(["go", *args], cwd=REPO, env=go_env(CACHE), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace", **kw)


def keep_crash(pkg: str, name: str, dest: Path, output: str) -> None:
    dest.mkdir(parents=True, exist_ok=True)
    (dest / "output.txt").write_text(output, encoding="utf-8")
    saved = REPO / pkg / "testdata" / "fuzz" / name
    if saved.is_dir():
        shutil.copytree(saved, dest / "inputs", dirs_exist_ok=True)


def fuzz_target(pkg: str, name: str, each: int, corpus: Path, crashes: Path) -> dict:
    """Replays the saved inputs of the target, then fuzzes it for `each` seconds. Returns what the test case says."""
    dest = crashes / target_dir(pkg, name)
    case = {"name": target_dir(pkg, name), "classname": pkg, "requested": each, "measured": 0, "execs": 0, "files": 0, "failure": "", "output": ""}
    started = time.monotonic()
    replay = go(["test", f"./{pkg}", "-run", f"^{name}$", "-count=1"])
    if replay.returncode != 0:
        keep_crash(pkg, name, dest, replay.stdout)
        case.update(failure="a saved input or a seed fails", output=replay.stdout[-4000:], wall=time.monotonic() - started)
        return case
    cache = corpus / target_dir(pkg, name)
    cache.mkdir(parents=True, exist_ok=True)
    run = go(["test", f"./{pkg}", "-run", "^$", "-fuzz", f"^{name}$", f"-fuzztime={each}s", f"-test.fuzzcachedir={cache}"])
    case["measured"], case["execs"] = progress(run.stdout)
    case["files"] = sum(1 for p in cache.rglob("*") if p.is_file())
    if run.returncode != 0:
        keep_crash(pkg, name, dest, run.stdout)
        case.update(failure="the fuzzer found a failing input or did not run", output=run.stdout[-4000:])
    return case


def write_junit(path: Path, cases: list[dict]) -> None:
    suite = ET.Element("testsuite", name="fuzz", tests=str(len(cases)), failures=str(sum(1 for c in cases if c["failure"])))
    for c in cases:
        e = ET.SubElement(suite, "testcase", classname=c["classname"], name=c["name"], time=str(c["measured"]))
        props = ET.SubElement(e, "properties")
        for key, value in (("seconds_requested", c["requested"]), ("seconds_measured", c["measured"]), ("execs", c["execs"]), ("corpus_files", c["files"])):
            ET.SubElement(props, "property", name=key, value=str(value))
        if c["failure"]:
            ET.SubElement(e, "failure", message=c["failure"]).text = c["output"]
    path.parent.mkdir(parents=True, exist_ok=True)
    ET.ElementTree(suite).write(path, encoding="utf-8", xml_declaration=True)


def verdict(cases: list[dict]) -> list[str]:
    """What is wrong with the run: the empty list is a pass."""
    bad = []
    for c in cases:
        if c["failure"]:
            bad.append(f"{c['name']}: {c['failure']}")
        elif c["measured"] < ENOUGH * c["requested"]:
            bad.append(f"{c['name']}: measured {c['measured']} of {c['requested']} seconds")
    return bad


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--seconds", type=int, required=True, help="seconds for all the targets together")
    ap.add_argument("--corpus", type=Path, required=True)
    ap.add_argument("--crashes", type=Path, required=True)
    ap.add_argument("--cache", type=Path, help="a folder for the build and module caches of Go (may be wiped at any time); never the corpus")
    ap.add_argument("--junit", type=Path, required=True)
    a = ap.parse_args(argv)
    # `go test` runs the fuzzer in the folder of the package, so every folder is made absolute first.
    a.corpus, a.crashes, a.junit = a.corpus.resolve(), a.crashes.resolve(), a.junit.resolve()
    global CACHE
    CACHE = a.cache.resolve() if a.cache else None
    try:
        targets = load_targets()
        each = plan(a.seconds, len(targets))
    except ValueError as e:
        print(f"fuzz.py: {e}", file=sys.stderr)
        return 2
    if CACHE:
        for sub in ("go-build", "go-mod"):  # Go makes them when it needs them, and a module with no dependencies needs no module cache: they are always there
            (CACHE / sub).mkdir(parents=True, exist_ok=True)
    a.corpus.mkdir(parents=True, exist_ok=True)
    a.crashes.mkdir(parents=True, exist_ok=True)
    got = go(["mod", "download"])
    if got.returncode != 0:
        print(got.stdout, file=sys.stderr)
        return 1
    cases = []
    for pkg, name in targets:
        c = fuzz_target(pkg, name, each, a.corpus, a.crashes)
        cases.append(c)
        print(f"{'FAIL' if c['failure'] else 'ok  '} {pkg} {name}: {c['measured']} of {c['requested']} s, {c['execs']} execs, {c['files']} corpus files", flush=True)
    write_junit(a.junit, cases)
    bad = verdict(cases)
    for line in bad:
        print(f"fuzz.py: {line}", file=sys.stderr)
    print(f"{len(cases)} targets, {len(bad)} not passed, {each} s each")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
