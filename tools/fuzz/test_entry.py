#!/usr/bin/env python3
"""Tests of tools/fuzz.py, the one entry point of the fuzzing. Writes JUnit XML.

  python3 -I tools/fuzz/test_entry.py [--junit FILE]

The runs use a small Go module that is made in a temporary folder: one target that passes, one that fails on an input that starts with "x".
"""
import argparse
import importlib.util
import os
import sys
import tempfile
import unittest
import unittest.mock
import xml.etree.ElementTree as ET
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("fuzz_entry", ROOT / "tools" / "fuzz.py")
fuzz = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fuzz)

GOOD = '''package demo

import "testing"

func FuzzGood(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {
		n := 0
		for _, c := range []byte(s) {
			switch {
			case c < 'A':
				n++
			case c < 'a':
				n += 2
			default:
				n += 3
			}
		}
		_ = n
	})
}
'''
BAD = '''package demo

import "testing"

func FuzzBad(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 0 && s[0] == 'x' {
			t.Fatal("found")
		}
	})
}
'''


class Parts(unittest.TestCase):
    def test_progress(self):
        out = "fuzz: elapsed: 0s, execs: 0 (0/sec)\nfuzz: elapsed: 3s, execs: 1200 (400/sec)\nfuzz: elapsed: 4s, execs: 1700 (500/sec)\nPASS\n"
        self.assertEqual(fuzz.progress(out), (4, 1700))
        self.assertEqual(fuzz.progress("no progress"), (0, 0))

    def test_progress_after_the_first_minute(self):
        # Go prints a duration: 59s, 1m0s, 1m3s, 1h0m0s, 1h2m3s. Read as seconds only, a run of an hour was measured as 59 seconds.
        for text, seconds in (("59s", 59), ("1m0s", 60), ("1m3s", 63), ("3m25s", 205), ("1h0m0s", 3600), ("1h2m3s", 3723)):
            out = f"fuzz: elapsed: 0s, execs: 0 (0/sec)\nfuzz: elapsed: {text}, execs: 900 (3/sec), new interesting: 0 (total: 5)\n"
            self.assertEqual(fuzz.progress(out), (seconds, 900), text)

    def test_plan(self):
        self.assertEqual(fuzz.plan(100, 4), 25)
        self.assertEqual(fuzz.plan(101, 4), 25)
        self.assertEqual(fuzz.plan(4, 4), 1)
        with self.assertRaises(ValueError):
            fuzz.plan(3, 4)
        with self.assertRaises(ValueError):
            fuzz.plan(10, 0)

    def case(self, requested, measured, failure=""):
        return {"name": "t", "classname": "p", "requested": requested, "measured": measured, "execs": 5, "files": 2, "failure": failure, "output": "log"}

    def test_verdict(self):
        self.assertEqual(fuzz.verdict([self.case(10, 9)]), [])
        self.assertEqual(len(fuzz.verdict([self.case(10, 8)])), 1)
        self.assertEqual(len(fuzz.verdict([self.case(10, 10, "boom")])), 1)

    def test_junit(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d) / "sub" / "j.xml"
            fuzz.write_junit(path, [self.case(10, 9), self.case(10, 0, "boom")])
            root = ET.parse(path).getroot()
            cases = list(root.iter("testcase"))
            self.assertEqual(len(cases), 2)
            props = {p.get("name"): p.get("value") for p in cases[0].iter("property")}
            self.assertEqual(props, {"seconds_requested": "10", "seconds_measured": "9", "execs": "5", "corpus_files": "2"})
            self.assertIsNone(cases[0].find("failure"))
            self.assertEqual(cases[1].find("failure").get("message"), "boom")

    def test_target_dir(self):
        self.assertEqual(fuzz.target_dir("internal/pypi", "FuzzParse"), "internal_pypi.FuzzParse")


class Runs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        mod = self.dir / "mod"
        (mod / "good").mkdir(parents=True)
        (mod / "bad").mkdir()
        (mod / "go.mod").write_text("module example.test/demo\n\ngo 1.26\n")
        (mod / "good" / "demo_test.go").write_text(GOOD)
        (mod / "bad" / "demo_test.go").write_text(BAD)
        self.mod = mod
        self.saved = (fuzz.REPO, fuzz.load_targets)
        fuzz.REPO = mod
        self.addCleanup(lambda: (setattr(fuzz, "REPO", self.saved[0]), setattr(fuzz, "load_targets", self.saved[1])))

    def run_main(self, targets, seconds, *extra):
        fuzz.load_targets = lambda: targets
        self.addCleanup(lambda: setattr(fuzz, "CACHE", None))
        argv = ["--seconds", str(seconds), "--corpus", str(self.dir / "corpus"), "--crashes", str(self.dir / "crashes"), "--junit", str(self.dir / "j.xml"), *extra]
        return fuzz.main(argv)

    def cases(self):
        return {c.get("name"): c for c in ET.parse(self.dir / "j.xml").getroot().iter("testcase")}

    def test_pass_keeps_the_corpus(self):
        self.assertEqual(self.run_main([("good", "FuzzGood")], 4), 0)
        case = self.cases()["good.FuzzGood"]
        props = {p.get("name"): int(p.get("value")) for p in case.iter("property")}
        self.assertEqual(props["seconds_requested"], 4)
        self.assertGreaterEqual(props["seconds_measured"], 4 * 0.9)
        self.assertGreater(props["execs"], 0)
        self.assertGreater(props["corpus_files"], 0)  # Go wrote what it found into the folder that was given
        self.assertTrue(any(p.is_file() for p in (self.dir / "corpus" / "good.FuzzGood").rglob("*")))
        self.assertTrue((self.dir / "corpus" / "good.FuzzGood").is_dir())
        self.assertEqual(list((self.dir / "crashes").iterdir()), [])

    def test_a_failing_input_is_a_failure_and_is_kept(self):
        self.assertEqual(self.run_main([("good", "FuzzGood"), ("bad", "FuzzBad")], 20), 1)
        cases = self.cases()
        self.assertIsNone(cases["good.FuzzGood"].find("failure"))
        self.assertIsNotNone(cases["bad.FuzzBad"].find("failure"))
        found = sorted(p.name for p in (self.dir / "crashes" / "bad.FuzzBad").rglob("*") if p.is_file())
        self.assertIn("output.txt", found)
        self.assertGreater(len(found), 1, found)  # the input that Go wrote beside the log

    def test_a_saved_input_that_fails_is_a_failure_before_the_fuzzing(self):
        saved = self.mod / "bad" / "testdata" / "fuzz" / "FuzzBad"
        saved.mkdir(parents=True)
        (saved / "x1").write_text('go test fuzz v1\nstring("x")\n')
        self.assertEqual(self.run_main([("bad", "FuzzBad")], 4), 1)
        case = self.cases()["bad.FuzzBad"]
        self.assertIn("saved input", case.find("failure").get("message"))
        self.assertEqual({p.get("name"): p.get("value") for p in case.iter("property")}["seconds_measured"], "0")
        self.assertTrue((self.dir / "crashes" / "bad.FuzzBad" / "output.txt").is_file())

    def test_the_cache_holds_the_caches_of_go_and_not_the_corpus(self):
        cache = self.dir / "cache"
        self.assertEqual(self.run_main([("good", "FuzzGood")], 4, "--cache", str(cache)), 0)
        self.assertTrue(any(p.is_file() for p in (cache / "go-build").rglob("*")))  # the build cache of Go is there
        self.assertTrue((cache / "go-mod").is_dir())
        names = {p.name for p in cache.iterdir()}
        self.assertEqual(names, {"go-build", "go-mod"})  # nothing else, and no corpus
        self.assertTrue(any(p.is_file() for p in (self.dir / "corpus" / "good.FuzzGood").rglob("*")))  # the corpus is in --corpus
        props = {p.get("name"): int(p.get("value")) for p in self.cases()["good.FuzzGood"].iter("property")}
        self.assertGreater(props["corpus_files"], 0)

    def test_a_relative_cache_and_corpus_are_made_absolute(self):
        old = Path.cwd()
        os.chdir(self.dir)
        self.addCleanup(os.chdir, old)
        fuzz.load_targets = lambda: [("good", "FuzzGood")]
        self.addCleanup(lambda: setattr(fuzz, "CACHE", None))
        code = fuzz.main(["--seconds", "4", "--corpus", "rel-corpus", "--crashes", "rel-crashes", "--cache", "rel-cache", "--junit", "rel.xml"])
        self.assertEqual(code, 0)
        self.assertTrue((self.dir / "rel-cache" / "go-build").is_dir())
        self.assertTrue(any(p.is_file() for p in (self.dir / "rel-corpus" / "good.FuzzGood").rglob("*")))  # not under the package folder
        self.assertFalse((self.mod / "good" / "rel-corpus").exists())
        self.assertEqual(len(list(ET.parse(self.dir / "rel.xml").getroot().iter("testcase"))), 1)

    def test_the_environment_of_go(self):
        self.assertIsNone(fuzz.go_env(None))
        env = fuzz.go_env(Path("rel/c"))
        self.assertTrue(Path(env["GOCACHE"]).is_absolute() and env["GOCACHE"].endswith("rel/c/go-build"))
        self.assertTrue(Path(env["GOMODCACHE"]).is_absolute() and env["GOMODCACHE"].endswith("rel/c/go-mod"))
        self.assertIn("-modcacherw", env["GOFLAGS"].split())
        with unittest.mock.patch.dict(os.environ, {"GOFLAGS": "-mod=readonly"}):
            self.assertEqual(fuzz.go_env(Path("c"))["GOFLAGS"], "-mod=readonly -modcacherw")  # what was set stays

    def test_too_few_seconds(self):
        self.assertEqual(self.run_main([("good", "FuzzGood"), ("bad", "FuzzBad")], 1), 2)
        self.assertFalse((self.dir / "j.xml").exists())

    def test_no_target(self):
        self.assertEqual(self.run_main([], 10), 2)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--junit", type=Path)
    args = ap.parse_args()
    result = unittest.TextTestRunner(verbosity=2).run(unittest.defaultTestLoader.loadTestsFromModule(sys.modules[__name__]))
    if args.junit:
        suite = ET.Element("testsuite", name="fuzz-entry", tests=str(result.testsRun), failures=str(len(result.failures) + len(result.errors)))
        bad = {str(t): text for t, text in result.failures + result.errors}
        for test in unittest.defaultTestLoader.loadTestsFromModule(sys.modules[__name__]):
            for t in test:
                e = ET.SubElement(suite, "testcase", classname=type(t).__name__, name=t._testMethodName)
                if str(t) in bad:
                    ET.SubElement(e, "failure", message="failed").text = bad[str(t)]
        args.junit.parent.mkdir(parents=True, exist_ok=True)
        ET.ElementTree(suite).write(args.junit, encoding="utf-8", xml_declaration=True)
    return 0 if result.wasSuccessful() else 1


if __name__ == "__main__":
    sys.exit(main())
