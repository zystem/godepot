#!/usr/bin/env python3
"""The proof of the login at a directory (step 8 of the plan, A1, A4), run against the program and a real directory of yours. It changes nothing in the directory. It needs the stand of
blobgate-stand.py and openssl, and these variables (the names of the users and groups are those of your directory):

  L_URL          ldaps://dc.example.com:636, or ldap://dc.example.com:389 (then StartTLS is used)
  L_CA           the certificate to trust (PEM): that of the authority (ca.crt) or the server's own (server.crt); given with PUT /api/v1/ldap/ca and removed at the end
  L_SERVER_NAME  a name the certificate must have (optional; with a ca.crt it is needed when the URL has a name or address the certificate lacks)
  L_BIND_PW_BY_FILE=1: the program is given that password in a file (GODEPOT_CRED_LDAP_FILE), not in its environment
  L_BIND_DN      the service account                  L_BIND_PW      its password
  L_USER_BASE, L_USER_FILTER (with {user}; it must not take disabled people), L_GROUP_BASE, L_GROUP_FILTER (optional)
  L_USER, L_PW     a person and their password        L_GROUP        a group the person is in (directly, or through others when the filter follows them)
  L_OTHER_GROUP    a group the person is not in
  L_REFUSED        names that must not get in with L_PW (a disabled one, one with an expired password; spaces between, optional)

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/ldap-run.py

It starts the program on port 19290 (metrics 19292), prints one line for each, and exits 1 when anything failed.
"""
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, basic, cmd, http, port_in_use, suffix  # noqa: E402

REQUIRED = ["L_URL", "L_CA", "L_BIND_DN", "L_BIND_PW", "L_USER_BASE", "L_USER_FILTER", "L_GROUP_BASE", "L_USER", "L_PW", "L_GROUP", "L_OTHER_GROUP"]


def main() -> int:
    e = os.environ
    missing = [k for k in REQUIRED if not e.get(k)]
    if missing:
        print(f"ldap-run: these variables are not set: {' '.join(missing)} (the first lines of this file say what they are)", file=sys.stderr)
        return 1
    port, mport = 19290, 19292
    for p in (port, mport):
        if port_in_use(p):
            print(f"ldap-run: port {p} is in use", file=sys.stderr)
            return 1
    repo = f"files-{suffix()}"
    ldap = {"url": e["L_URL"], "bind_dn": e["L_BIND_DN"], "password_env": "GODEPOT_CRED_LDAP", "user_base": e["L_USER_BASE"], "user_filter": e["L_USER_FILTER"], "group_base": e["L_GROUP_BASE"], "refresh": "2s"}
    if e["L_URL"].startswith("ldap://"):
        ldap["start_tls"] = True
    if e.get("L_SERVER_NAME"):
        ldap["server_name"] = e["L_SERVER_NAME"]
    if e.get("L_GROUP_FILTER"):
        ldap["group_filter"] = e["L_GROUP_FILTER"]
    settings = {"repositories": [{"name": repo, "format": "raw", "kind": "hosted"}], "ldap": ldap, "grants": [
        {"group": e["L_GROUP"], "repositories": [repo], "paths": ["mine/**"], "actions": ["read", "write"]},
        {"group": e["L_OTHER_GROUP"], "repositories": [repo], "paths": ["theirs/**"], "actions": ["read", "write"]}]}
    with Run("ldap-run", port, mport, width=9) as r:
        # the password of the service account: in a file of the program's own, or in its environment, never in the arguments of a command
        senv = dict(r.env)
        if e.get("L_BIND_PW_BY_FILE") == "1":
            pwfile = r.work / "bind-password"
            fd = os.open(pwfile, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "w") as f:
                f.write(e["L_BIND_PW"] + "\n")
            for k in ("L_BIND_PW", "GODEPOT_CRED_LDAP"):
                senv.pop(k, None)
            senv["GODEPOT_CRED_LDAP_FILE"] = str(pwfile)
            r.env.pop("GODEPOT_CRED_LDAP", None)
        else:
            r.env["GODEPOT_CRED_LDAP"] = e["L_BIND_PW"]
            senv = dict(r.env)
        rc, out = r.godepot("validate")
        if rc != 0:
            print(out)
            return 1
        r.migrate()
        r.env = senv
        r.start()
        r.apply(settings)
        base = r.base

        def code(method: str, path: str, body: bytes | str | None = None, headers: dict[str, str] | None = None) -> int:
            return http(method, base + path, body, headers)[0]

        def login(user: str, password: str) -> tuple[int, dict]:
            c, body, _ = http("POST", f"{base}/api/v1/login", json.dumps({"account": user, "password": password}))
            try:
                return c, json.loads(body)
            except ValueError:
                return c, {}

        admin_name = f"ldaprun-{suffix()}"
        r.new_account(admin_name, admin=True)
        at = r.new_token(admin_name, "admin", life="1h")
        adm = {"Authorization": f"Bearer {at}"}
        data = b"data\n"
        try:
            http("DELETE", f"{base}/api/v1/ldap/ca", headers=adm)
            before = login(e["L_USER"], e["L_PW"])[0]
            ca = Path(e["L_CA"]).read_bytes()
            put, ca_body, _ = http("PUT", f"{base}/api/v1/ldap/ca", ca, adm)
            fp = subprocess.run(["openssl", "x509", "-in", e["L_CA"], "-noout", "-fingerprint", "-sha256"], stdout=subprocess.PIPE, check=True).stdout.decode()
            want = re.sub(r".*=", "", fp.strip()).replace(":", "").lower()
            if before == 503 and put == 200 and want in ca_body.decode(errors="replace"):
                r.report("trust", "ok", "without the certificate a login is 503; PUT /api/v1/ldap/ca takes it (200) and answers with the SHA-256 that openssl shows")
            else:
                r.report("trust", "FAILED", f"before={before} put={put} {ca_body[:300].decode(errors='replace')} {r.details()}")

            _, answer = login(e["L_USER"], e["L_PW"])
            tok = answer.get("token", "")
            bearer = {"Authorization": f"Bearer {tok}"}
            who = http("GET", f"{base}/api/v1/whoami", headers=bearer)[1].decode(errors="replace")
            mine = code("PUT", f"/repository/{repo}/mine/a", data, bearer)
            theirs = code("PUT", f"/repository/{repo}/theirs/a", data, bearer)
            adm_code = code("GET", "/api/v1/accounts", headers=bearer)
            if tok.startswith("gd_") and (mine, theirs, adm_code) == (201, 403, 403):
                r.report("login", "ok", f"{e['L_USER']} logged in at the directory: the grant of {e['L_GROUP']} lets them write (201), that of {e['L_OTHER_GROUP']} does not apply (403), the admin API is closed (403)")
            else:
                r.report("login", "FAILED", f"token={tok[:3]} mine={mine} theirs={theirs} admin={adm_code} who={who} {r.details()}")

            basic_c = code("GET", f"/repository/{repo}/mine/a", headers={"Authorization": basic(e["L_USER"], e["L_PW"])})
            caps = code("GET", f"/repository/{repo}/mine/a", headers={"Authorization": basic(e["L_USER"].upper(), e["L_PW"])})
            wrong = login(e["L_USER"], "not the password at all")[0]
            if (basic_c, caps, wrong) == (200, 200, 401):
                r.report("password", "ok", "the directory's password works in basic authentication, also with the name in capitals (200); a wrong one is 401")
            else:
                r.report("password", "FAILED", f"basic={basic_c} caps={caps} wrong={wrong} {r.details()}")

            def directory_errors() -> int:
                return r.log.read_text(errors="replace").count('"action":"directory"')

            errors_before = directory_errors()  # the login before the certificate was given is one of them
            time.sleep(3)  # longer than "refresh": the next request asks the directory again
            again = code("GET", f"/repository/{repo}/mine/a", headers=bearer)
            if again == 200 and directory_errors() == errors_before:
                r.report("refresh", "ok", "after the time of refresh the token still works: the person and the groups were asked again, with no error")
            else:
                r.report("refresh", "FAILED", f"{again} {r.details()}")

            if e.get("L_REFUSED"):
                got, bad = "", False
                for n in e["L_REFUSED"].split():
                    c = login(n, e["L_PW"])[0]
                    got += f" {n}={c}"
                    bad = bad or c != 401
                if not bad:
                    r.report("refused", "ok", f"not let in:{got}")
                else:
                    r.report("refused", "FAILED", f"{got} {r.details()}")

            log = r.log.read_text(errors="replace")
            if e["L_PW"] in log or e["L_BIND_PW"] in log or (tok and tok.split("_", 1)[-1] in log):
                r.report("log", "FAILED", "a secret is in the log")
            else:
                r.report("log", "ok", "neither password, nor the token, is in the log of the program")
        finally:
            http("DELETE", f"{base}/api/v1/ldap/ca", headers=adm)
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
