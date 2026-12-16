#!/usr/bin/env python3
"""Checks the provenance of what a release made, the way a user does: `gh attestation verify` of each subject, against this repository and the workflow that must have signed it.

  verify.py OWNER/REPO TAG SUBJECT...

A SUBJECT is a file, or an image or a chart as `oci://ghcr.io/owner/name@sha256:...`. Each is checked for the signer workflow
`OWNER/REPO/.github/workflows/release.yml` and the ref `refs/tags/TAG`. A new attestation may take a moment to be found, so a failed try is repeated
(5 tries, 5 seconds apart); the last failure is printed and the exit code is 1. Run by the release workflow before anything is published as a release.
"""
import re
import subprocess
import sys
import time

TRIES, PAUSE = 5, 5.0


def verify(repo: str, tag: str, subject: str, run=subprocess.run, sleep=time.sleep) -> bool:
    argv = ["gh", "attestation", "verify", subject, "-R", repo, "--signer-workflow", f"{repo}/.github/workflows/release.yml", "--source-ref", f"refs/tags/{tag}"]
    for n in range(1, TRIES + 1):
        p = run(argv, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
        if p.returncode == 0:
            print(f"verified  {subject}", flush=True)
            return True
        if n < TRIES:
            sleep(PAUSE)
        else:
            print(f"NOT verified  {subject}\n{p.stdout}", file=sys.stderr, flush=True)
    return False


def main(argv: list[str]) -> int:
    if len(argv) < 4 or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*", argv[1]) or not re.fullmatch(r"v[0-9][0-9A-Za-z.+-]*", argv[2]) or any(s.startswith("-") for s in argv[3:]):
        print("usage: verify.py OWNER/REPO vX.Y.Z SUBJECT...", file=sys.stderr)
        return 2
    repo, tag, subjects = argv[1], argv[2], argv[3:]
    bad = [s for s in subjects if not verify(repo, tag, s)]
    if bad:
        print(f"{len(bad)} of {len(subjects)} subjects could not be verified", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
