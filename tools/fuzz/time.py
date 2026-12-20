#!/usr/bin/env python3
"""Prints the seconds for ALL the targets together that the workflow gives to tools/fuzz.py: pull_request 400 (about 20 s for each of 17 targets), schedule 10200 (2 h 50 min), a manual run the time that was typed
(30m by default; a number and s, m or h)."""
import re
import sys

PLAN = {"pull_request": 400, "schedule": 10200}
UNIT = {"s": 1, "m": 60, "h": 3600}


def seconds(event: str, typed: str) -> int | None:
    if event in PLAN:
        return PLAN[event]
    m = re.fullmatch(r"([0-9]+)([smh])", typed or "30m")
    if event == "workflow_dispatch" and m:
        return int(m.group(1)) * UNIT[m.group(2)]
    return None


def main(argv: list[str]) -> int:
    event = argv[1] if len(argv) > 1 else ""
    typed = argv[2] if len(argv) > 2 else ""
    n = seconds(event, typed)
    if n is None:
        print(f"time.py: no fuzz time for the event {event!r} and the input {typed!r}", file=sys.stderr)
        return 2
    print(n)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
