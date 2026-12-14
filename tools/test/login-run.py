#!/usr/bin/env python3
"""The proof of the passwords of local accounts (step 8 of the plan, part 1), run against the program: `set-password` reads the password from the standard input; the password is the password of basic
authentication for the data of the account (not for the admin API); POST /api/v1/login gives a token for it; five wrong passwords lock the account; and the real `npm login` (through a terminal, as a
person types it) gets a token from the registry and publishes with it. It needs the stand of blobgate-stand.py and npm:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/login-run.py

It starts the program on port 19090 (metrics 19092), prints one line for each, and exits 1 when anything failed.
"""
import json
import os
import pty
import select
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, basic, cmd, http, suffix, tail  # noqa: E402


def npm_login(user: str, pw: str, registry: str, env: dict[str, str]) -> str:
    """The real `npm login`, through a terminal: what it asks is answered as a person types it."""
    pid, fd = pty.fork()
    if pid == 0:
        os.execvpe("npm", ["npm", "login", "--registry=" + registry, "--auth-type=legacy"], env)
    out = b""
    answers = [user.encode() + b"\n", pw.encode() + b"\n", b"me@example.org\n"]
    t0 = time.time()
    while time.time() - t0 < 40:
        ready, _, _ = select.select([fd], [], [], 1)
        if ready:
            try:
                d = os.read(fd, 4096)
            except OSError:
                break
            if not d:
                break
            out += d
            last = out.split(b"\n")[-1].lower()
            if answers and (b"username" in last or b"password" in last or b"email" in last):
                os.write(fd, answers.pop(0))
                time.sleep(0.3)
    try:
        os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        pass
    return out.decode(errors="replace")


def main() -> int:
    sfx = suffix()
    repo, acct, admin = f"npm-{sfx}", f"dev{sfx}", f"root{sfx}"
    pw = f"{acct} has a password"
    settings = {"repositories": [{"name": repo, "format": "npm", "kind": "hosted"}], "grants": [{"account": acct, "repositories": [repo], "actions": ["read", "write"]}]}
    with Run("login-run", 19090, 19092, width=9) as r:
        r.migrate()
        r.new_account(acct)
        r.new_account(admin, admin=True)
        _, out = r.godepot("set-password", acct, input=pw + "\n")
        r.start()
        r.apply(settings)
        base = r.base

        def code(method: str, url: str, body: str | None = None, headers: dict[str, str] | None = None) -> int:
            return http(method, url, body, headers)[0]

        # 1. set-password, basic authentication with the password, login for a token.
        if f"the password of {acct} is set" not in out:
            r.report("cli", "FAILED", f"set-password: {out}")
        _, resp, _ = http("POST", f"{base}/api/v1/login", json.dumps({"account": acct, "password": pw, "life_seconds": 3600}))
        tok = json.loads(resp).get("token", "")
        c_tok = code("GET", f"{base}/repository/{repo}/zz", headers={"Authorization": f"Bearer {tok}"})  # the token is the account's: read is allowed, 404 for a package that is not there
        c_basic = code("GET", f"{base}/repository/{repo}/zz", headers={"Authorization": basic(acct, pw)})  # the password in basic authentication: the same
        c_wrong = code("GET", f"{base}/repository/{repo}/zz", headers={"Authorization": basic(acct, "not the right password")})
        c_admin = code("GET", f"{base}/api/v1/accounts", headers={"Authorization": basic(acct, pw)})  # the password does not open the admin API
        if tok.startswith("gd_") and (c_tok, c_basic, c_wrong) == (404, 404, 401) and c_admin != 200:
            r.report("basic", "ok", f"set-password from stdin; login gave a token; the password works in basic authentication for data (404 = allowed, no such package), a wrong one is 401, and the admin API is not opened by it ({c_admin})")
        else:
            r.report("basic", "FAILED", f"tok={tok} tokrc={c_tok} basic={c_basic} wrong={c_wrong} admin={c_admin}")

        # 2. The real npm login, through a terminal, then a publish with the token it wrote.
        home = r.work / "home"
        pkg = r.work / "pkg"
        home.mkdir()
        pkg.mkdir()
        env = {**os.environ, "HOME": str(home)}
        login_out = npm_login(acct, pw, f"{base}/repository/{repo}/", env)
        (pkg / "package.json").write_text('{"name":"zz-login","version":"1.0.0"}\n')
        (pkg / "i.js").write_text("a\n")
        _, pubout = cmd(["npm", "publish", f"--registry={base}/repository/{repo}/"], cwd=pkg, env=env)
        npmrc = (home / ".npmrc").read_text() if (home / ".npmrc").exists() else ""
        if "Logged in" in login_out and "_authToken" in npmrc and "+ zz-login@1.0.0" in pubout:
            r.report("npm", "ok", "npm login (typed at a terminal) got a token and wrote it to .npmrc; npm publish with it worked")
        else:
            r.report("npm", "FAILED", f"{tail(login_out, 3)} / {tail(pubout)}")

        # 3. Five wrong passwords lock the account: 429 with Retry-After, also for the right password; a token that was made before is not touched.
        for _ in range(5):
            code("POST", f"{base}/api/v1/login", json.dumps({"account": acct, "password": "wrong password here"}))
        l_code, _, hdr = http("POST", f"{base}/api/v1/login", json.dumps({"account": acct, "password": pw}))
        l_ra = {k.lower(): v for k, v in hdr.items()}.get("retry-after", "")
        b_code = code("GET", f"{base}/repository/{repo}/zz", headers={"Authorization": basic(acct, pw)})
        t_code = code("GET", f"{base}/repository/{repo}/zz", headers={"Authorization": f"Bearer {tok}"})
        if l_code == 429 and l_ra and b_code == 429 and t_code == 404:
            r.report("lock", "ok", f"five wrong passwords: 429 (Retry-After {l_ra} s) for login and basic authentication, also with the right password; the token made before still works")
        else:
            r.report("lock", "FAILED", f"login={l_code} ra={l_ra} basic={b_code} token={t_code}")
        # The log has no password.
        if r.logged(pw):
            r.report("log", "FAILED", "the password is in the log")
        else:
            r.report("log", "ok", "the password is nowhere in the log of the program")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
