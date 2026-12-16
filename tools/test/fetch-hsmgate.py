#!/usr/bin/env python3
"""Fetch a release of hsmgate for the tests that run against the real service (cmd/godepot/hsmgate_test.go) and check its signature.

    tools/test/fetch-hsmgate.py VERSION DIR      e.g. 0.12.4 /tmp/hsmgate

It downloads hsmgate-linux-amd64 and its .sigstore.json from the release v<VERSION> of github.com/zystem/hsmgate into DIR (a new or empty directory), checks the keyless signature with
cosign (the identity of the release workflow of that tag), makes the file executable, and prints its path. When GITHUB_ENV is set it also adds GODEPOT_TEST_HSMGATE_BIN=<path> to it, for the
next steps of a workflow. Nothing is run from the downloaded file here. Exit 1 when anything fails: a file that was not verified is not used.
"""
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

REPO = "zystem/hsmgate"
ASSET = "hsmgate-linux-amd64"
ISSUER = "https://token.actions.githubusercontent.com"


TRIES, PAUSE = 4, 10.0  # a network that fails once is no reason to fail the whole test job; a signature that fails is (cosign below has no retry)


def download(url: str, dest: Path, opener=urllib.request.urlopen, sleep=time.sleep) -> None:
    """Gets the file. A timeout, a lost connection or a 5xx is tried again (TRIES times, PAUSE seconds apart) and each failure is printed; any other answer (a 404 above all) fails at once."""
    for n in range(1, TRIES + 1):
        try:
            with opener(url, timeout=120) as r, open(dest, "wb") as f:  # https, GitHub's own release host
                while chunk := r.read(1 << 20):
                    f.write(chunk)
            return
        except urllib.error.HTTPError as e:
            if e.code < 500 or n == TRIES:
                raise
            reason = f"HTTP {e.code}"
        except (urllib.error.URLError, OSError, TimeoutError) as e:
            if n == TRIES:
                raise
            reason = repr(e)
        print(f"fetch-hsmgate: {url}: {reason}; try {n} of {TRIES}, again in {PAUSE:.0f} s", file=sys.stderr, flush=True)
        sleep(PAUSE)


def main(argv: list[str]) -> int:
    if len(argv) != 3 or not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", argv[1]):
        print(__doc__, file=sys.stderr)
        return 2
    version, out = argv[1], Path(argv[2])
    if out.exists() and any(out.iterdir()):
        print(f"fetch-hsmgate: {out} is not empty", file=sys.stderr)
        return 2
    out.mkdir(parents=True, exist_ok=True)
    base = f"https://github.com/{REPO}/releases/download/v{version}"
    binary, bundle = out / ASSET, out / (ASSET + ".sigstore.json")
    download(f"{base}/{ASSET}", binary)
    download(f"{base}/{ASSET}.sigstore.json", bundle)
    identity = f"https://github.com/{REPO}/.github/workflows/release.yml@refs/tags/v{version}"
    subprocess.run(
        ["cosign", "verify-blob", "--bundle", str(bundle), "--certificate-identity", identity, "--certificate-oidc-issuer", ISSUER, "--", str(binary)],
        check=True,
    )
    binary.chmod(0o755)
    print(binary)
    if env := os.environ.get("GITHUB_ENV"):
        with open(env, "a") as f:
            f.write(f"GODEPOT_TEST_HSMGATE_BIN={binary}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
