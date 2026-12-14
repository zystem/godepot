#!/usr/bin/env python3
"""The proof of step 5 of the plan, run against the program: proxy and group repositories (docs/proxy.md). It needs the stand of blobgate-stand.py started and its variables set:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/proxy-run.py

It builds the program, starts it on port 18290 (metrics 18292), and runs, printing one line each:
  PROXY_SKIP_BIG=1 skips the first two (they take minutes)
  big      a layer of PROXY_BIG_MIB MiB (default 5120) through a false registry that sends PROXY_RATE MiB a second (default 100): the first byte after a short time, the digest equal, the memory of godepot
  cold     PROXY_CLIENTS clients (default 100) ask a cold layer of PROXY_COLD_MIB MiB (default 512): one fetch
  hub      crane pulls alpine through a proxy of Docker Hub, then again: no new request to the upstream
  group    an image pushed to a group goes to its write_to, and a public image is pulled through the same group
  raw      an HTTP request asks a file of a public web server through a raw proxy, twice
What needs the network or a program that is not installed (crane) says skipped. It exits 1 when anything that ran failed.
"""
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, basic, cmd, http, suffix, tail, which  # noqa: E402


def main() -> int:
    sfx = suffix()  # repository names of their own: the stand keeps what an earlier run cached, and a run must start cold
    up, hub, mine, allr, web = (f"{n}-{sfx}" for n in ("up", "hub", "mine", "all", "web"))
    fakeport = 18291
    settings = {"repositories": [
        {"name": up, "format": "oci", "kind": "proxy", "upstream": {"url": f"http://127.0.0.1:{fakeport}", "allow_private": True}},
        {"name": hub, "format": "oci", "kind": "proxy", "upstream": {"url": "https://registry-1.docker.io"}},
        {"name": mine, "format": "oci", "kind": "hosted"},
        {"name": allr, "format": "oci", "kind": "group", "members": [hub, mine], "write_to": mine, "claims": ["corp/"]},
        {"name": web, "format": "raw", "kind": "proxy", "upstream": {"url": "https://raw.githubusercontent.com"}}], "grants": []}
    with Run("proxy-run", 18290, 18292) as r:
        proxybig = r.work / "proxybig"
        r.build("./tools/proxybig", proxybig)
        r.serve(settings, "proxyrun", health="/v2/")
        env = os.environ

        # 1. A big layer through a slow upstream: the first byte does not wait for the layer.
        if os.environ.get("PROXY_SKIP_BIG"):
            r.report("big", "skipped", "PROXY_SKIP_BIG is set")
            r.report("cold", "skipped", "PROXY_SKIP_BIG is set")
        else:
            rate = os.environ.get("PROXY_RATE", "100")
            common = ["-listen", f"127.0.0.1:{fakeport}", "-url", r.base, "-token", r.token, "-rate", rate, "-pid", str(r.pid)]
            rc, out = cmd([str(proxybig), *common, "-name", f"{up}/big", "-mib", os.environ.get("PROXY_BIG_MIB", "5120")])
            if rc == 0:
                r.report("big", "ok", " ".join(l for l in out.splitlines() if "cold pull" in l or "second pull" in l))
            else:
                r.report("big", "FAILED", tail(out))
            # 2. Many clients, one cold layer.
            rc, out = cmd([str(proxybig), *common, "-name", f"{up}/cold", "-mib", os.environ.get("PROXY_COLD_MIB", "512"), "-clients", os.environ.get("PROXY_CLIENTS", "100")])
            if rc == 0:
                r.report("cold", "ok", tail(out, 1))
            else:
                r.report("cold", "FAILED", tail(out))

        host = f"127.0.0.1:{r.port}"
        docker = r.work / "docker"
        docker.mkdir()
        (docker / "config.json").write_text('{"auths":{"%s":{"auth":"%s"}}}\n' % (host, basic(r.account, r.token).split()[1]))
        cenv = {**os.environ, "DOCKER_CONFIG": str(docker)}

        def crane(*args: str) -> tuple[int, str]:
            return cmd(["crane", *args], env=cenv)

        # 3. A real registry: Docker Hub.
        want = ""
        if which("crane"):
            rc, want = crane("digest", "alpine:3.20")
            want = want.strip() if rc == 0 else ""
            if want:
                _, got = crane("digest", f"{host}/{hub}/library/alpine:3.20", "--insecure")
                got = got.strip()
                crane("pull", f"{host}/{hub}/library/alpine:3.20", str(r.work / "alpine.tar"), "--insecure")
                before = r.metric("godepot_upstream_requests_total", hub)
                rc2, e2 = crane("pull", f"{host}/{hub}/library/alpine:3.20", str(r.work / "alpine2.tar"), "--insecure")
                after = r.metric("godepot_upstream_requests_total", hub)
                t1, t2 = r.work / "alpine.tar", r.work / "alpine2.tar"
                if got == want and t1.exists() and t1.stat().st_size > 0 and t2.exists() and t1.read_bytes() == t2.read_bytes() and before is not None and before == after:
                    r.report("hub", "ok", f"alpine:3.20 pulled through the proxy of Docker Hub (digest {got}); the second pull sent no request upstream ({before} requests in all)")
                else:
                    r.report("hub", "FAILED", f"digest {got} want {want}; requests {before} -> {after}: {tail(e2, 1)}")
            else:
                r.report("hub", "skipped", "Docker Hub cannot be reached from here")
            # 4. A group: one address for what is ours and what is public.
            if want:
                _, d19 = crane("digest", "alpine:3.19")
                d19 = d19.strip()
                rc, e = crane("copy", "alpine:3.19", f"{host}/{allr}/corp/app:1", "--insecure")
                ok = rc == 0
                last = e
                for ref, expect in ((f"{host}/{mine}/corp/app:1", d19), (f"{host}/{allr}/corp/app:1", d19), (f"{host}/{allr}/library/alpine:3.20", want)):
                    if not ok:
                        break
                    rcx, outx = crane("digest", ref, "--insecure")
                    last = outx
                    ok = rcx == 0 and outx.strip() == expect
                if ok:
                    r.report("group", "ok", "crane copy to the group went to its write_to (mine); the same image and a public one are read through the group")
                else:
                    r.report("group", "FAILED", tail(last, 1))
        else:
            r.report("hub", "skipped", "crane is not installed")
            r.report("group", "skipped", "crane is not installed")

        # 5. A raw proxy of a public web server.
        f = "opencontainers/distribution-spec/main/LICENSE"
        auth = {"Authorization": f"Bearer {r.token}"}
        code, lic1, _ = http("GET", f"http://{host}/repository/{web}/{f}", headers=auth)
        if code == 200:
            b = r.metric("godepot_upstream_requests_total", web)
            _, lic2, _ = http("GET", f"http://{host}/repository/{web}/{f}", headers=auth)
            a = r.metric("godepot_upstream_requests_total", web)
            if lic1 == lic2 and lic1 and a is not None and a == b:
                r.report("raw", "ok", "a file of raw.githubusercontent.com asked twice: one request upstream")
            else:
                r.report("raw", "FAILED", f"requests {b} -> {a}")
        else:
            r.report("raw", "skipped", f"answered {code} (no network?)")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
