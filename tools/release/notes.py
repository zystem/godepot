#!/usr/bin/env python3
"""The text of a release: notes.py VERSION prints the section "## [VERSION]" of CHANGELOG.md, with its links to files made whole for the tag.
It fails when there is no such section: a release says what is in it.

GITHUB_REPOSITORY (owner/name) names the repository of the links; zystem/godepot when it is not set.
"""
import os
import re
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
VERSION = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$")


def section(text: str, version: str) -> str:
    """The lines after the heading that begins with "## [VERSION]" up to the next "## [" heading, without the newlines at the end."""
    head = f"## [{version}]"
    on, lines = False, []
    for line in text.splitlines():
        if line.startswith(head):
            on = True
            continue
        if line.startswith("## ["):
            on = False
        if on:
            lines.append(line)
    return "\n".join(lines).rstrip("\n")


def absolute(text: str, base: str) -> str:
    """Links to docs/ and README.md become links into the tree of the tag."""
    return re.sub(r"\]\((docs/[^)]+|README\.md[^)]*)\)", lambda m: f"]({base}/{m.group(1)})", text)


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print("usage: notes.py VERSION", file=sys.stderr)
        return 2
    version = argv[1]
    if not VERSION.match(version):
        print(f"notes.py: {version!r} is not a version", file=sys.stderr)
        return 2
    text = section((REPO / "CHANGELOG.md").read_text(encoding="utf-8"), version)
    if not text.strip(" \n"):
        print(f'notes.py: CHANGELOG.md has no section "## [{version}]"', file=sys.stderr)
        return 1
    repository = os.environ.get("GITHUB_REPOSITORY") or "zystem/godepot"
    print(absolute(text, f"https://github.com/{repository}/blob/v{version}"))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
