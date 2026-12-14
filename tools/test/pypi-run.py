#!/usr/bin/env python3
"""The proof of the format pypi (step 6 of the plan), run against the program with the real clients: `twine` uploads a wheel to a group (it goes to the group's write_to), `pip` installs it from the
group; a public package (six) is installed through a proxy of pypi.org, the second time sending nothing upstream; a claimed name is not asked of pypi.org. It needs the stand of blobgate-stand.py,
python3 with venv, and the network (twine is installed into a temporary virtual environment):

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/pypi-run.py

It starts the program on port 18590 (metrics 18592), prints one line for each, and exits 1 when anything that ran failed; what needs the network says skipped.
"""
import base64
import hashlib
import os
import sys
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, cmd, cmd2, reachable, suffix, tail  # noqa: E402


def wheel(path: Path) -> None:
    """A wheel built by hand."""
    files = {
        "godepot_demo/__init__.py": b'def hello():\n    return "hello from godepot"\n',
        "godepot_demo-1.0.dist-info/METADATA": b"Metadata-Version: 2.1\nName: godepot-demo\nVersion: 1.0\nRequires-Python: >=3.8\nSummary: a demo\n\nA demo.\n",
        "godepot_demo-1.0.dist-info/WHEEL": b"Wheel-Version: 1.0\nGenerator: by hand\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
    }
    rec = []
    for n, b in files.items():
        d = base64.urlsafe_b64encode(hashlib.sha256(b).digest()).rstrip(b"=").decode()
        rec.append(f"{n},sha256={d},{len(b)}")
    rec.append("godepot_demo-1.0.dist-info/RECORD,,")
    files["godepot_demo-1.0.dist-info/RECORD"] = ("\n".join(rec) + "\n").encode()
    with zipfile.ZipFile(path, "w") as z:
        for n, b in files.items():
            z.writestr(n, b)


def main() -> int:
    sfx = suffix()
    mine, pub, allr = f"mine-{sfx}", f"pub-{sfx}", f"all-{sfx}"
    settings = {"repositories": [
        {"name": mine, "format": "pypi", "kind": "hosted"},
        {"name": pub, "format": "pypi", "kind": "proxy", "upstream": {"url": "https://pypi.org", "file_hosts": ["files.pythonhosted.org"]}},
        {"name": allr, "format": "pypi", "kind": "group", "members": [pub, mine], "write_to": mine, "claims": ["corp-"]}], "grants": []}
    with Run("pypi-run", 18590, 18592) as r:
        r.serve(settings, "pyrun")
        index = f"http://{r.account}:{r.token}@127.0.0.1:{r.port}/repository/{allr}/simple/"
        venv = r.work / "venv"
        pip = venv / "bin" / "pip"
        rc, _ = cmd([sys.executable, "-m", "venv", str(venv)])
        if rc != 0 or cmd([str(pip), "install", "-q", "twine"])[0] != 0:
            r.report("hosted", "skipped", "twine could not be installed into a virtual environment (no network?)")
            return r.exit_code

        def pipdl(dest: str, *what: str) -> tuple[int, str]:
            return cmd([str(pip), "download", "-q", "--no-cache-dir", "--no-deps", "-d", str(r.work / dest), "--index-url", index, "--trusted-host", "127.0.0.1", *what])

        # 1. A wheel of ours, built by hand, uploaded by twine through the group, installed by pip from the group.
        (r.work / "dist").mkdir()
        wheel(r.work / "dist" / "godepot_demo-1.0-py3-none-any.whl")
        rc, out = cmd([str(venv / "bin" / "twine"), "upload", "--non-interactive", "--repository-url", f"{r.base}/repository/{allr}/legacy/", "-u", r.account, "-p", r.token, str(r.work / "dist" / "godepot_demo-1.0-py3-none-any.whl")])
        if rc == 0:
            prc, pout = cmd([str(pip), "install", "-q", "--no-cache-dir", "--target", str(r.work / "site"), "--index-url", index, "--trusted-host", "127.0.0.1", "godepot-demo"])
            _, got = cmd([sys.executable, "-c", "import godepot_demo; print(godepot_demo.hello())"], env={**os.environ, "PYTHONPATH": str(r.work / "site")})
            if got.strip() == "hello from godepot":
                r.report("hosted", "ok", f'twine uploaded a wheel to the group (write_to), pip installed it from the group: "{got.strip()}"')
            else:
                r.report("hosted", "FAILED", f"pip: {tail(pout)} / {got.strip()}")
        else:
            r.report("hosted", "FAILED", f"twine: {tail(out, 3)}")

        # 2. A public package through the proxy of pypi.org, twice, with no pip cache.
        if reachable("https://pypi.org/simple/six/"):
            _, o1 = pipdl("dl1", "six==1.16.0")
            b = r.metric("godepot_upstream_requests_total", pub)
            pipdl("dl2", "six==1.16.0")
            a = r.metric("godepot_upstream_requests_total", pub)
            f1 = sorted((r.work / "dl1").glob("*")) if (r.work / "dl1").exists() else []
            f2 = sorted((r.work / "dl2").glob("*")) if (r.work / "dl2").exists() else []
            if f1 and f2 and f1[0].read_bytes() == f2[0].read_bytes() and b is not None and b == a:
                r.report("proxy", "ok", f"six==1.16.0 downloaded through the proxy of pypi.org (files.pythonhosted.org is the file host), the hash checked; again with no pip cache: no request upstream ({b} in all)")
            else:
                r.report("proxy", "FAILED", f"{tail(o1)} requests {b} -> {a}")
            # 3. A claimed prefix: not found, and not asked.
            b = r.metric("godepot_upstream_requests_total", pub)
            rc, _ = pipdl("dl3", "corp-internal")
            a = r.metric("godepot_upstream_requests_total", pub)
            if rc != 0 and b == a:
                r.report("group", "ok", "corp-internal is not found, and pypi.org was not asked (claimed prefix)")
            else:
                r.report("group", "FAILED", f"rc {rc}; requests {b} -> {a}")
        else:
            r.report("proxy", "skipped", "pypi.org cannot be reached from here")
            r.report("group", "skipped", "pypi.org cannot be reached from here")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
