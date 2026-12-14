#!/usr/bin/env python3
"""The proof of the format npm (step 6 of the plan), run against the program with the real client: `npm publish` sends a package to a group (it goes to the group's write_to), `npm install` takes it
from the group, `npm dist-tag`, `npm deprecate` and `npm unpublish` change it; public packages are installed through a proxy of registry.npmjs.org, the second time (with an empty npm cache)
sending nothing upstream; a claimed name is not asked of npmjs. It needs the stand of blobgate-stand.py, npm and node, and the network:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/npm-run.py

It starts the program on port 18690 (metrics 18692), prints one line for each, and exits 1 when anything that ran failed; what needs the network says skipped.
"""
import json
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, cmd, cmd2, reachable, suffix, tail, which  # noqa: E402


def main() -> int:
    if not which("npm"):
        print("npm-run: npm is not installed", file=sys.stderr)
        return 1
    sfx = suffix()
    mine, pub, allr = f"mine-{sfx}", f"pub-{sfx}", f"all-{sfx}"
    settings = {"repositories": [
        {"name": mine, "format": "npm", "kind": "hosted"},
        {"name": pub, "format": "npm", "kind": "proxy", "upstream": {"url": "https://registry.npmjs.org"}},
        {"name": allr, "format": "npm", "kind": "group", "members": [pub, mine], "write_to": mine, "claims": ["@corp/", "corp-"]}], "grants": []}
    with Run("npm-run", 18690, 18692, width=9) as r:
        r.serve(settings, "npmrun")
        reg = f"{r.base}/repository/{allr}/"
        # the token goes in a file of npm's own, as npm wants it; the cache of npm is in the work directory
        (r.work / "npmrc").write_text(f"registry={reg}\n//127.0.0.1:{r.port}/repository/{allr}/:_authToken={r.token}\naudit=false\nfund=false\nupdate-notifier=false\n")

        def npmc(*args: str, cache: int = 1, cwd: Path | None = None) -> tuple[int, str]:
            return cmd(["npm", "--userconfig", str(r.work / "npmrc"), "--cache", str(r.work / f"cache-{cache}"), *args], cwd=cwd)

        def node(cwd: Path, expr: str, print_: bool = False) -> str:
            return cmd(["node", "-p" if print_ else "-e", expr], cwd=cwd)[1].strip()

        # 1. A package of ours, published to the group (npm sends it to write_to), a second version with a tag, installed from the group.
        demo, app = r.work / "demo", r.work / "app"
        demo.mkdir()
        app.mkdir()
        (demo / "package.json").write_text('{"name": "@corp/demo", "version": "1.0.0", "main": "index.js", "description": "a demo", "dependencies": {}}\n')
        (demo / "index.js").write_text('module.exports = () => "hello from godepot"\n')
        rc, out = npmc("publish", cwd=demo)
        if rc != 0:
            errs = [l for l in out.splitlines() if "npm ERR" in l and "complete log" not in l][:6]
            r.report("hosted", "FAILED", f"npm publish: {' '.join(errs)}")
        else:
            cmd(["npm", "version", "1.1.0", "--no-git-tag-version"], cwd=demo)
            npmc("publish", "--tag", "next", cwd=demo)
            (app / "package.json").write_text('{"name": "app", "version": "1.0.0", "private": true}\n')
            rc, out = npmc("install", "@corp/demo", cache=2, cwd=app)
            got = node(app, 'console.log(require("@corp/demo")())')
            ver = node(app, 'require("@corp/demo/package.json").version', print_=True)
            if rc == 0 and got == "hello from godepot" and ver == "1.0.0":
                r.report("hosted", "ok", f'npm publish sent @corp/demo 1.0.0 and 1.1.0 (tag next) to the group; npm install took latest (1.0.0) from it: "{got}"')
            else:
                r.report("hosted", "FAILED", f"rc {rc}, {ver}, {got}: {tail(out, 3)}")

            # 2. The life of it: dist-tag, deprecate, a version that cannot be published over, unpublish of a version and of the package.
            why = []
            if "next: 1.1.0" not in npmc("dist-tag", "ls", "@corp/demo")[1]:
                why.append("tags")
            if npmc("dist-tag", "add", "@corp/demo@1.1.0", "latest")[0] != 0:
                why.append("dist-tag add")
            if npmc("view", "@corp/demo", "version")[1].strip() != "1.1.0":
                why.append("latest not moved")
            if npmc("deprecate", "@corp/demo@1.0.0", "use 1.1")[0] != 0:
                why.append("deprecate")
            if "use 1.1" not in npmc("view", "@corp/demo@1.0.0", "deprecated")[1]:
                why.append("deprecated not shown")
            cmd(["npm", "version", "1.0.0", "--no-git-tag-version", "--allow-same-version"], cwd=demo)
            with open(demo / "index.js", "a") as f:
                f.write("// other bytes\n")
            _, rp = npmc("publish", cwd=demo)
            if not re.search(r"EPUBLISHCONFLICT|cannot publish over|409", rp, re.I):
                why.append("republish was not refused: " + " ".join([l for l in rp.splitlines() if "notice" not in l][:4]))
            if npmc("unpublish", "@corp/demo@1.0.0", "--force")[0] != 0:
                why.append("unpublish version")
            if "1.0.0" in npmc("view", "@corp/demo", "versions")[1]:
                why.append("version still listed")
            if npmc("unpublish", "@corp/demo", "--force")[0] != 0:
                why.append("unpublish package")
            if npmc("view", "@corp/demo", "version")[0] == 0:
                why.append("package still there")
            if not why:
                r.report("lifecycle", "ok", "dist-tag ls/add, deprecate, a second publish of 1.0.0 with other bytes refused, unpublish of a version and of the package")
            else:
                r.report("lifecycle", "FAILED", "; ".join(why))

        # 3. Public packages through the proxy of registry.npmjs.org, twice, the second time with an empty npm cache.
        if reachable("https://registry.npmjs.org/left-pad"):
            p1, p2 = r.work / "p1", r.work / "p2"
            for d in (p1, p2):
                d.mkdir()
                (d / "package.json").write_text('{"name": "p", "version": "1.0.0", "private": true}\n')
            pkgs = ["left-pad@1.3.0", "@isaacs/string-locale-compare@1.1.0"]
            rc, out = npmc("install", *pkgs, cache=3, cwd=p1)
            b = r.metric("godepot_upstream_requests_total", pub)
            rc2, out2 = npmc("install", *pkgs, cache=4, cwd=p2)
            a = r.metric("godepot_upstream_requests_total", pub)
            has = node(p2, 'console.log(require("left-pad")("7", 3, "0"))')
            if rc == 0 and rc2 == 0 and has == "007" and (p2 / "node_modules/@isaacs/string-locale-compare/package.json").is_file() and b is not None and b == a:
                r.report("proxy", "ok", f"left-pad and a scoped package installed through the proxy of registry.npmjs.org, the hashes checked; again with an empty npm cache: no request upstream ({b} in all)")
            else:
                r.report("proxy", "FAILED", f'rc {rc}/{rc2}, "{has}", requests {b} -> {a}: {tail(out + out2, 3)}')
            # 4. A claimed name: not found, and not asked.
            b = r.metric("godepot_upstream_requests_total", pub)
            rc, out = npmc("install", "corp-internal", cache=5, cwd=p1)
            rc3, out3 = npmc("install", "@corp/ui", cache=5, cwd=p1)
            a = r.metric("godepot_upstream_requests_total", pub)
            if rc != 0 and rc3 != 0 and "404" in out and b == a:
                r.report("group", "ok", "corp-internal and @corp/ui are not found, and registry.npmjs.org was not asked (claimed)")
            else:
                r.report("group", "FAILED", f"rc {rc}/{rc3}; requests {b} -> {a}: {tail(out, 3)}")
        else:
            r.report("proxy", "skipped", "registry.npmjs.org cannot be reached from here")
            r.report("group", "skipped", "registry.npmjs.org cannot be reached from here")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
