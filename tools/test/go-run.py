#!/usr/bin/env python3
"""The proof of the format go (step 6 of the plan), run against the program with the real go command: a module published to a hosted repository and built from it, a public module through a proxy of
proxy.golang.org (the second download, with an empty module cache, sends nothing upstream), and a group whose claim keeps a name of ours from the public proxy. It needs the stand of blobgate-stand.py:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/go-run.py

It starts the program on port 18490 (metrics 18492). It prints one line for each and exits 1 when anything that ran failed; what needs the network or a tool that is missing says skipped.
"""
import io
import os
import sys
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, cmd, cmd2, http, reachable, suffix, tail  # noqa: E402


def main() -> int:
    sfx = suffix()
    mods, pub, allr = f"mods-{sfx}", f"pub-{sfx}", f"all-{sfx}"
    settings = {"repositories": [
        {"name": mods, "format": "go", "kind": "hosted"},
        {"name": pub, "format": "go", "kind": "proxy", "anonymous_read": True, "upstream": {"url": "https://proxy.golang.org"}},
        {"name": allr, "format": "go", "kind": "group", "anonymous_read": True, "members": [pub, mods], "write_to": mods, "claims": ["corp.example.com/"]}], "grants": []}
    with Run("go-run", 18490, 18492) as r:
        r.serve(settings, "gorun")
        # no credentials: the go command refuses to send them over plain HTTP, so these repositories are readable by anyone (anonymous_read); a publish uses the token
        proxy = f"{r.base}/repository"

        def genv(n: int, **extra: str) -> dict[str, str]:
            return {**os.environ, "GOPATH": str(r.work / f"gopath{n}"), "GOMODCACHE": str(r.work / f"modcache{n}"), "GOFLAGS": "-mod=mod", "GOTOOLCHAIN": "local", **extra}

        def app(name: str, module: str, main_go: str) -> Path:
            d = r.work / name
            d.mkdir()
            (d / "go.mod").write_text(f"module {module}\n\ngo 1.21\n")
            (d / "main.go").write_text(main_go)
            return d

        # The go command sends no credentials over HTTP (it says "refusing to pass credentials to insecure URL"): reading with a token needs TLS in front, which is not run here.
        # 1. A module of ours: zipped as the go command zips it, published, then built by a consumer from the group.
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as z:
            z.writestr("example.com/hello@v1.0.0/go.mod", "module example.com/hello\n\ngo 1.21\n")
            z.writestr("example.com/hello@v1.0.0/hello.go", 'package hello\n\nfunc Greeting() string { return "hello from godepot" }\n')
        code, body, _ = http("PUT", f"{r.base}/repository/{allr}/example.com/hello/@v/v1.0.0.zip", buf.getvalue(), {"Authorization": f"Bearer {r.token}"})
        d1 = app("app", "example.com/app", 'package main\n\nimport (\n\t"fmt"\n\n\t"example.com/hello"\n)\n\nfunc main() { fmt.Println(hello.Greeting()) }\n')
        if code == 201:
            rc, out, err = cmd2(["go", "run", "."], cwd=d1, env=genv(1, GOPROXY=f"{proxy}/{allr}", GOSUMDB="off"))
            if out.strip() == "hello from godepot":
                r.report("hosted", "ok", f'a module zipped, published to the group (write_to), built by go run from the group: "{out.strip()}"')
            else:
                r.report("hosted", "FAILED", f"go run said: {out.strip()} {tail(err)}")
        else:
            r.report("hosted", "FAILED", f"the publish answered {code}: {body.decode(errors='replace')}")

        # 2. A public module through the proxy, with the real checksum database (the proxy answers 404 to its path, and go asks the database itself).
        if reachable("https://proxy.golang.org/github.com/google/uuid/@v/list"):
            d2 = app("app2", "example.com/app2", 'package main\n\nimport (\n\t"fmt"\n\n\t"github.com/google/uuid"\n)\n\nfunc main() { fmt.Println(len(uuid.NewString())) }\n')
            _, out, err = cmd2(["go", "run", "."], cwd=d2, env=genv(2, GOPROXY=f"{proxy}/{pub}"))
            b = r.metric("godepot_upstream_requests_total", pub)
            _, out2, err2 = cmd2(["go", "run", "."], cwd=d2, env=genv(3, GOPROXY=f"{proxy}/{pub}"))
            a = r.metric("godepot_upstream_requests_total", pub)
            if out.strip() == "36" and out2.strip() == "36" and b is not None and b == a:
                r.report("proxy", "ok", f"github.com/google/uuid through the proxy of proxy.golang.org with the real checksum database; again with an empty module cache: no request upstream ({b} in all)")
            else:
                r.report("proxy", "FAILED", f"go run said: {out.strip()} / {out2.strip()} {tail(err + err2)}; requests {b} -> {a}")
            # 3. The claim: a name under a claimed prefix is not asked of the public proxy, even though the group lists it first.
            b = r.metric("godepot_upstream_requests_total", pub)
            rc, out = cmd(["go", "mod", "download", "corp.example.com/internal@v1.0.0"], cwd=d2, env=genv(4, GOPROXY=f"{proxy}/{allr}", GOSUMDB="off"))
            a = r.metric("godepot_upstream_requests_total", pub)
            if rc != 0 and (b or "0") == (a or "0"):
                r.report("group", "ok", "corp.example.com/internal is not found, and the public proxy was not asked (claimed prefix)")
            else:
                r.report("group", "FAILED", f"rc {rc}; requests {b or 0} -> {a or 0}: {out}")
        else:
            r.report("proxy", "skipped", "proxy.golang.org cannot be reached from here")
            r.report("group", "skipped", "proxy.golang.org cannot be reached from here")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
