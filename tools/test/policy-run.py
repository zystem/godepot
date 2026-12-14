#!/usr/bin/env python3
"""The proof of the cooldown and the block lists (step 7 of the plan), run against the program with the real clients and the real registries. For each of npm, pip and go the script asks the registry
when two versions of a small package were published, sets the cooldown between the two ages so that the newer is held back, and checks what the client does: it takes the older, and a request for
the newer by name is refused with the words; then a block list names a version and the client does not get it. It needs the stand of blobgate-stand.py, npm, python3 with venv, go, and the network:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/policy-run.py

It starts the program on port 18990 (metrics 18992), prints one line for each, and exits 1 when anything that ran failed; what needs the network says skipped.
"""
import datetime
import json
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, cmd, cmd2, http, reachable, suffix, tail  # noqa: E402


def age_hours(stamp: str) -> int:
    """How many whole hours ago."""
    t = datetime.datetime.fromisoformat(stamp.replace("Z", "+00:00"))
    return int((datetime.datetime.now(datetime.timezone.utc) - t).total_seconds() // 3600)


def get_json(url: str, accept: str | None = None):
    return json.loads(http("GET", url, headers={"Accept": accept} if accept else {})[1])


def main() -> int:
    sfx = suffix()
    if not (reachable("https://registry.npmjs.org/left-pad") and reachable("https://pypi.org/simple/six/") and reachable("https://proxy.golang.org/github.com/google/uuid/@v/list")):
        print(f"{'policy':<9} {'skipped':<8} the public registries cannot be reached from here")
        return 0
    # The times of the versions, as the registries say them.
    npm = get_json("https://registry.npmjs.org/left-pad")["time"]
    files = {f["filename"]: f["upload-time"] for f in get_json("https://pypi.org/simple/six/", "application/vnd.pypi.simple.v1+json")["files"]}
    go_new = get_json("https://proxy.golang.org/github.com/google/uuid/@v/v1.6.0.info")["Time"]
    go_old = get_json("https://proxy.golang.org/github.com/google/uuid/@v/v1.5.0.info")["Time"]

    def mid(new: str, old: str) -> str:
        return f"{(age_hours(new) + age_hours(old)) // 2}h"

    cn = mid(npm["1.3.0"], npm["1.2.0"])
    cp = mid(files["six-1.17.0-py2.py3-none-any.whl"], files["six-1.16.0-py2.py3-none-any.whl"])
    cg = mid(go_new, go_old)
    # Two repositories of each format: one with a cooldown between the two ages, one with a block list.
    pyup = {"url": "https://pypi.org", "file_hosts": ["files.pythonhosted.org"]}
    settings = {"repositories": [
        {"name": f"npm-cool-{sfx}", "format": "npm", "kind": "proxy", "upstream": {"url": "https://registry.npmjs.org", "cooldown": cn}},
        {"name": f"npm-block-{sfx}", "format": "npm", "kind": "proxy", "upstream": {"url": "https://registry.npmjs.org", "block": ["left-pad@1.3.0"]}},
        {"name": f"pypi-cool-{sfx}", "format": "pypi", "kind": "proxy", "upstream": {**pyup, "cooldown": cp}},
        {"name": f"pypi-block-{sfx}", "format": "pypi", "kind": "proxy", "upstream": {**pyup, "block": ["six@1.17.0"]}},
        {"name": f"go-cool-{sfx}", "format": "go", "kind": "proxy", "anonymous_read": True, "upstream": {"url": "https://proxy.golang.org", "cooldown": cg}},
        {"name": f"go-block-{sfx}", "format": "go", "kind": "proxy", "anonymous_read": True, "upstream": {"url": "https://proxy.golang.org", "block": ["github.com/google/uuid@v1.6.0"]}}], "grants": []}
    with Run("policy-run", 18990, 18992, width=9) as r:
        r.serve(settings, "polrun", actions="read")
        base = f"{r.base}/repository"
        auth = {"Authorization": f"Bearer {r.token}"}

        # npm
        def npmc(repo: str, cwd: Path, *args: str) -> tuple[int, str]:
            return cmd(["npm", "--registry", f"{base}/{repo}/", f"--//127.0.0.1:{r.port}/repository/{repo}/:_authToken={r.token}", "--cache", str(r.work / f"npmcache-{repo}"),
                        "--audit=false", "--fund=false", "--update-notifier=false", *args], cwd=cwd)

        def version(cwd: Path) -> str:
            return cmd(["node", "-p", 'require("left-pad/package.json").version'], cwd=cwd)[1].strip()

        n1, n2 = r.work / "n1", r.work / "n2"
        for d in (n1, n2):
            d.mkdir()
            (d / "package.json").write_text('{"name":"p","version":"1.0.0","private":true}\n')
        npmc(f"npm-cool-{sfx}", n1, "install", "left-pad")
        got = version(n1)
        url = f"{base}/npm-cool-{sfx}/left-pad/-/left-pad-1.3.0.tgz"
        code, body, _ = http("GET", url, headers=auth)
        npmc(f"npm-block-{sfx}", n2, "install", "left-pad")
        got2 = version(n2)
        bcode = http("GET", f"{base}/npm-block-{sfx}/left-pad/-/left-pad-1.3.0.tgz", headers=auth)[0]
        if got == "1.2.0" and code == 403 and b"will be served from" in body and got2 == "1.2.0" and bcode == 403:
            r.report("npm", "ok", f'cooldown {cn}: npm install left-pad took 1.2.0 (the latest, 1.3.0, is held back); 1.3.0 by name is 403 "...will be served from..."; with the block list the same')
        else:
            r.report("npm", "FAILED", f"cool={got}/{code} block={got2}/{bcode}: {body.decode(errors='replace')}")

        # pip
        venv = r.work / "venv"
        if cmd([sys.executable, "-m", "venv", str(venv)])[0] == 0:
            def pipc(repo: str, dest: str, *what: str) -> tuple[int, str]:
                return cmd([str(venv / "bin" / "pip"), "download", "-q", "--no-cache-dir", "--no-deps", "-d", str(r.work / dest), "--index-url",
                            f"http://{r.account}:{r.token}@127.0.0.1:{r.port}/repository/{repo}/simple/", "--trusted-host", "127.0.0.1", *what])

            def listing(dest: str) -> str:
                d = r.work / dest
                return " ".join(sorted(p.name for p in d.iterdir())) if d.exists() else ""

            pipc(f"pypi-cool-{sfx}", "p1", "six")
            f1 = listing("p1")
            rc, out = pipc(f"pypi-cool-{sfx}", "p1b", "six==1.17.0")
            pipc(f"pypi-block-{sfx}", "p2", "six")
            f2 = listing("p2")
            if f1.startswith("six-1.16.0") and rc != 0 and f2.startswith("six-1.16.0"):
                r.report("pip", "ok", f"cooldown {cp}: pip took six 1.16.0 (1.17.0 is held back and not in the index); pip install six==1.17.0 fails; with the block list the same")
            else:
                r.report("pip", "FAILED", f"cool={f1} rc={rc} block={f2}: {tail(out)}")
        else:
            r.report("pip", "skipped", "python3 venv is not available")

        # go
        def gc(repo: str, *argv: str, cwd: Path) -> tuple[int, str, str]:
            env = {**os.environ, "GOFLAGS": "-mod=mod", "GOPATH": str(r.work / f"gopath-{repo}"), "GOMODCACHE": str(r.work / f"gomod-{repo}"), "GOPROXY": f"{base}/{repo}",
                   "GONOSUMDB": "*", "GONOSUMCHECK": "1", "GOSUMDB": "off"}
            return cmd2(list(argv), cwd=cwd, env=env)

        g1, g2 = r.work / "g1", r.work / "g2"
        for d in (g1, g2):
            d.mkdir()
            (d / "go.mod").write_text("module demo\n\ngo 1.20\n")
        gc(f"go-cool-{sfx}", "go", "get", "github.com/google/uuid", cwd=g1)
        v1 = gc(f"go-cool-{sfx}", "go", "list", "-m", "-f", "{{.Version}}", "github.com/google/uuid", cwd=g1)[1].strip()
        gc(f"go-block-{sfx}", "go", "get", "github.com/google/uuid", cwd=g2)
        v2 = gc(f"go-block-{sfx}", "go", "list", "-m", "-f", "{{.Version}}", "github.com/google/uuid", cwd=g2)[1].strip()
        gcode = http("GET", f"{base}/go-cool-{sfx}/github.com/google/uuid/@v/v1.6.0.info")[0]
        if v1 == "v1.5.0" and gcode == 403 and v2 == "v1.5.0":
            r.report("go", "ok", f"cooldown {cg}: go get github.com/google/uuid took {v1}, not v1.6.0, the latest (held back; by name 403); with the block list: {v2}")
        else:
            r.report("go", "FAILED", f"cool={v1}/{gcode} block={v2}")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
