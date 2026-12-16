#!/usr/bin/env python3
"""Prints the fuzz time for each target that the workflow gives to tools/fuzz/run.py: pull_request 20s, schedule 10m, a manual run the time that was typed (30m by default)."""
import re
import sys

PLAN = {"pull_request": "20s", "schedule": "10m"}


def main(argv: list[str]) -> int:
    event = argv[1] if len(argv) > 1 else ""
    typed = argv[2] if len(argv) > 2 else ""
    if event in PLAN:
        print(PLAN[event])
        return 0
    if event == "workflow_dispatch" and re.fullmatch(r"[0-9]+[smh]", typed or "30m"):
        print(typed or "30m")
        return 0
    print(f"time.py: no fuzz time for the event {event!r} and the input {typed!r}", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
