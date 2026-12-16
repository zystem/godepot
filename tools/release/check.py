#!/usr/bin/env python3
"""The checks of the release scripts: check.py [--junit FILE]. Writes the result as JUnit XML when asked; the exit code is the verdict.

  notes.py:   the section of a version is cut at the next heading, the links to docs/ and README.md become links into the tag, a missing section fails.
  package.py: the same commit gives the same archives (two runs, byte for byte), the archives hold LICENSE and godepot with owner 0 and the time of the commit, and checksums.txt is right.
"""
import hashlib
import subprocess
import sys
import tarfile
import tempfile
import time
import traceback
import xml.etree.ElementTree as ET
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import notes  # noqa: E402
import importlib.util  # noqa: E402
import io  # noqa: E402
import urllib.error  # noqa: E402
import bundle  # noqa: E402
import verify  # noqa: E402

CHANGELOG = "# Changes\n\n## [Unreleased]\n\nnothing\n\n## [1.2.3] - 2026-01-01\n\nSee [the page](docs/x.md#a) and [the readme](README.md#b) and [out](https://example.org/docs/y).\n\n- one\n\n## [1.2.2]\n\nold\n"


def test_notes_section() -> None:
    got = notes.section(CHANGELOG, "1.2.3")
    assert got.startswith("\nSee [the page]"), got
    assert got.endswith("- one"), got
    assert "old" not in got and "nothing" not in got


def test_notes_links() -> None:
    got = notes.absolute(notes.section(CHANGELOG, "1.2.3"), "https://github.com/o/r/blob/v1.2.3")
    assert "](https://github.com/o/r/blob/v1.2.3/docs/x.md#a)" in got, got
    assert "](https://github.com/o/r/blob/v1.2.3/README.md#b)" in got, got
    assert "](https://example.org/docs/y)" in got, got


def test_notes_missing() -> None:
    assert notes.section(CHANGELOG, "9.9.9").strip() == ""
    p = subprocess.run([sys.executable, "-I", str(HERE / "notes.py"), "9.9.9"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    assert p.returncode == 1 and b"no section" in p.stderr, (p.returncode, p.stderr)


def test_notes_rejects_what_is_not_a_version() -> None:
    p = subprocess.run([sys.executable, "-I", str(HERE / "notes.py"), "--x"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    assert p.returncode == 2, p.returncode


def test_package_is_repeatable() -> None:
    at = int(subprocess.run(["git", "log", "-1", "--format=%ct"], cwd=HERE, check=True, stdout=subprocess.PIPE).stdout.decode())
    with tempfile.TemporaryDirectory() as tmp:
        outs = [Path(tmp) / "a", Path(tmp) / "b"]
        for o in outs:
            subprocess.run([sys.executable, "-I", str(HERE / "package.py"), "0.0.0-check", str(o)], check=True)
        names = sorted(p.name for p in outs[0].iterdir())
        assert names == ["checksums.txt", "godepot_0.0.0-check_linux_amd64.tar.gz", "godepot_0.0.0-check_linux_arm64.tar.gz"], names
        for n in names:
            assert (outs[0] / n).read_bytes() == (outs[1] / n).read_bytes(), f"{n} differs between two runs"
        for line in (outs[0] / "checksums.txt").read_text().splitlines():
            digest, name = line.split("  ")
            assert hashlib.sha256((outs[0] / name).read_bytes()).hexdigest() == digest, name
        with tarfile.open(outs[0] / "godepot_0.0.0-check_linux_amd64.tar.gz") as tar:
            members = tar.getmembers()
            assert [m.name for m in members] == ["LICENSE", "godepot"], [m.name for m in members]
            for m in members:
                assert (m.uid, m.gid, m.mtime) == (0, 0, at), (m.name, m.uid, m.gid, m.mtime)
            assert [m.mode for m in members] == [0o644, 0o755]


class _Done:
    def __init__(self, code: int):
        self.returncode, self.stdout = code, "text"


def test_verify_asks_for_the_workflow_and_the_tag() -> None:
    seen = []

    def run(argv, **_):
        seen.append(argv)
        return _Done(0)

    assert verify.verify("o/r", "v1.2.3", "dist/x.tar.gz", run=run, sleep=lambda _: None)
    assert seen == [["gh", "attestation", "verify", "dist/x.tar.gz", "-R", "o/r", "--signer-workflow", "o/r/.github/workflows/release.yml", "--source-ref", "refs/tags/v1.2.3"]], seen


def test_verify_tries_again_and_then_fails() -> None:
    calls = []

    def run(argv, **_):
        calls.append(1)
        return _Done(1 if len(calls) < 3 else 0)

    assert verify.verify("o/r", "v1", "x", run=run, sleep=lambda _: None) and len(calls) == 3
    calls.clear()
    assert not verify.verify("o/r", "v1", "x", run=lambda argv, **_: (calls.append(1), _Done(1))[1], sleep=lambda _: None) and len(calls) == verify.TRIES


def test_verify_checks_its_arguments() -> None:
    for argv in (["verify.py"], ["verify.py", "o/r", "v1"], ["verify.py", "--x/r", "v1", "f"], ["verify.py", "o/r", "main", "f"]):
        assert verify.main(argv) == 2, argv


def test_bundle_is_copied_as_an_asset_and_checked() -> None:
    with tempfile.TemporaryDirectory() as tmp:
        src, dist = Path(tmp) / "b.jsonl", Path(tmp) / "dist"
        src.write_text('{"a": 1}\n{"b": 2}\n')
        assert bundle.main(["bundle.py", "1.2.3", str(src), str(dist)]) == 0
        assert (dist / "godepot_1.2.3.intoto.jsonl").read_text() == src.read_text()
        for bad in ("", "\n", "[1]\n", "not json\n"):
            src.write_text(bad)
            try:
                rc = bundle.main(["bundle.py", "1.2.3", str(src), str(dist)])
            except ValueError:  # json.JSONDecodeError: the file is not JSON lines
                rc = 1
            assert rc == 1, repr(bad)
        assert bundle.main(["bundle.py", "x", str(src), str(dist)]) == 2


def _fetch_hsmgate():
    spec = importlib.util.spec_from_file_location("fetch_hsmgate", HERE.parent / "test" / "fetch-hsmgate.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class _Body(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *_):
        pass


def test_fetch_hsmgate_tries_a_failed_download_again() -> None:
    fetch = _fetch_hsmgate()
    with tempfile.TemporaryDirectory() as tmp:
        dest, calls = Path(tmp) / "f", []

        def flaky(url, timeout):
            calls.append(1)
            if len(calls) < 3:
                raise TimeoutError("read timed out")
            return _Body(b"data")

        fetch.download("u", dest, flaky, lambda _: None)
        assert dest.read_bytes() == b"data" and len(calls) == 3
        calls.clear()

        def gone(url, timeout):
            calls.append(1)
            raise urllib.error.HTTPError(url, 404, "not found", {}, None)

        try:
            fetch.download("u", dest, gone, lambda _: None)
            raise AssertionError("a 404 was taken")
        except urllib.error.HTTPError:
            assert len(calls) == 1, "a 404 is not tried again"
        calls.clear()

        def dead(url, timeout):
            calls.append(1)
            raise TimeoutError("t")

        try:
            fetch.download("u", dest, dead, lambda _: None)
            raise AssertionError("a dead network was taken")
        except TimeoutError:
            assert len(calls) == fetch.TRIES


def main(argv: list[str]) -> int:
    junit = argv[2] if len(argv) == 3 and argv[1] == "--junit" else None
    if len(argv) not in (1, 3) or (len(argv) == 3 and not junit):
        print("usage: check.py [--junit FILE]", file=sys.stderr)
        return 2
    tests = [(n, f) for n, f in sorted(globals().items()) if n.startswith("test_") and callable(f)]
    suite = ET.Element("testsuite", name="tools/release", tests=str(len(tests)))
    failures = 0
    for name, fn in tests:
        case = ET.SubElement(suite, "testcase", classname="release", name=name)
        started = time.time()
        try:
            fn()
            print(f"ok    {name}")
        except Exception:
            failures += 1
            text = traceback.format_exc()
            ET.SubElement(case, "failure", message=text.strip().splitlines()[-1]).text = text
            print(f"FAIL  {name}\n{text}", file=sys.stderr)
        case.set("time", f"{time.time() - started:.3f}")
    suite.set("failures", str(failures))
    if junit:
        ET.ElementTree(suite).write(junit, encoding="utf-8", xml_declaration=True)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
