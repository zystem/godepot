#!/usr/bin/env python3
"""The proof of the exchange of a CI job's token (step 8 of the plan, A3), run against the program. The issuer is not our code: `openssl` makes its key and signs the job's tokens and a web server of
this script publishes the discovery document and the keys. A token is exchanged for one of godepot, which publishes a file with it; tokens that are not good are refused. The last line reads the keys of
the real issuer of GitHub Actions (it needs the network): a token that names it and has a real key id but is signed by us must be refused as not signed right, which shows that the keys were read.
It needs the stand of blobgate-stand.py and openssl:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/oidc-run.py

It starts the program on port 19190 (metrics 19192) and the issuer on 19191, prints one line for each, and exits 1 when anything that ran failed; what needs the network says skipped.
"""
import json
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, b64url, http, port_in_use, suffix  # noqa: E402

GITHUB = "https://token.actions.githubusercontent.com"


def openssl(*args: str, input: bytes | None = None) -> bytes:
    p = subprocess.run(["openssl", *args], input=input, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True)
    return p.stdout


def main() -> int:
    port, iport, mport = 19190, 19191, 19192
    for p in (port, iport, mport):
        if port_in_use(p):
            print(f"oidc-run: port {p} is in use", file=sys.stderr)
            return 1
    sfx = suffix()
    repo, acct = f"files-{sfx}", f"ci{sfx}"
    issuer = f"http://127.0.0.1:{iport}"
    with Run("oidc-run", port, mport, width=9) as r:
        # The issuer: a key of its own, the discovery document and the keys.
        key = r.work / "key.pem"
        key.write_bytes(openssl("genrsa", "2048"))
        modulus = openssl("rsa", "-in", str(key), "-noout", "-modulus").decode().strip().split("=", 1)[1]
        n = b64url(bytes.fromhex(modulus))
        pages = {"/.well-known/openid-configuration": json.dumps({"issuer": issuer, "jwks_uri": f"{issuer}/keys"}),
                 "/keys": json.dumps({"keys": [{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1", "n": n, "e": "AQAB"}]})}

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                body = pages.get(self.path)
                self.send_response(200 if body else 404)
                self.end_headers()
                self.wfile.write((body or "").encode())

            def log_message(self, *a):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", iport), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()

        def sign(kid: str, claims: dict) -> str:
            """A job token signed by openssl."""
            signed = b64url(json.dumps({"alg": "RS256", "typ": "JWT", "kid": kid}, separators=(",", ":")).encode()) + "." + b64url(json.dumps(claims, separators=(",", ":")).encode())
            return signed + "." + b64url(openssl("dgst", "-sha256", "-sign", str(key), input=signed.encode()))

        now = int(time.time())

        def claims(repository: str, ttl: int = 300) -> dict:
            return {"iss": issuer, "aud": "godepot", "sub": f"repo:{repository}:ref:refs/heads/main", "repository": repository, "ref": "refs/heads/main", "iat": now, "exp": now + ttl}

        settings = {"repositories": [{"name": repo, "format": "raw", "kind": "hosted"}],
                    "grants": [{"account": acct, "repositories": [repo], "actions": ["read", "write"]}],
                    "issuers": [{"name": "local", "url": issuer, "audience": "godepot", "allow_private": True}, {"name": "github", "url": GITHUB, "audience": "godepot"}],
                    "trusts": [{"issuer": "local", "account": acct, "claims": {"repository": "corp/app", "ref": "refs/heads/main"}, "paths": ["releases/**"]}]}
        r.migrate()
        r.new_account(acct, robot=True)
        r.start()
        r.apply(settings)
        base = r.base

        def exchange(job: str) -> tuple[int, dict]:
            code, body, _ = http("POST", f"{base}/api/v1/oidc/token", json.dumps({"token": job}))
            try:
                return code, json.loads(body)
            except ValueError:
                return code, {}

        def code(method: str, path: str, tok: str, body: bytes | None = None) -> int:
            return http(method, base + path, body, {"Authorization": f"Bearer {tok}"})[0]

        # 1. The exchange, and what the token it gives may do.
        job = sign("k1", claims("corp/app"))
        _, answer = exchange(job)
        tok = answer.get("token", "")
        left = int(answer.get("expires_at", 0) or 0) - int(time.time())
        data = key.read_bytes()
        c_put = code("PUT", f"/repository/{repo}/releases/app-1.0", tok, data)
        c_out = code("PUT", f"/repository/{repo}/other/x", tok, data)
        c_adm = code("GET", "/api/v1/accounts", tok)
        if tok.startswith("gd_") and 840 < left <= 900 and (c_put, c_out, c_adm) == (201, 403, 403):
            r.report("exchange", "ok", f"a token signed by openssl gave a godepot token for {left} s; it published releases/app-1.0 (201), not other/x (403), and opens no admin call (403)")
        else:
            r.report("exchange", "FAILED", f"left={left} put={c_put} out={c_out} admin={c_adm} {r.details()}")

        # 2. What is refused.
        other = exchange(sign("k1", claims("evil/app")))[0]
        old = exchange(sign("k1", claims("corp/app", -600)))[0]
        cut = exchange(job[:-4] + "AAAA")[0]
        if (other, old, cut) == (403, 401, 401):
            r.report("refused", "ok", "a job of another repository 403, an expired token 401, a changed signature 401")
        else:
            r.report("refused", "FAILED", f"other={other} old={old} cut={cut}")

        # 3. The log has the exchange and no token.
        if r.logged("oidc.exchange") and not r.logged(job) and not r.logged(tok.split("_", 1)[-1]):
            r.report("log", "ok", "the audit lines of oidc.exchange are there; neither the job's token nor godepot's is in the log")
        else:
            r.report("log", "FAILED", "see the log")

        # 4. The real issuer of GitHub Actions: its discovery document and keys are read.
        kid = ""
        c, jwks, _ = http("GET", f"{GITHUB}/.well-known/jwks", timeout=10)
        if c == 200:
            kid = json.loads(jwks)["keys"][0]["kid"]
        if not kid:
            r.report("github", "skipped", f"{GITHUB} cannot be reached from here")
        else:
            forged = sign(kid, {"iss": GITHUB, "aud": "godepot", "sub": "x", "exp": now + 300})
            c = exchange(forged)[0]
            if c == 401 and r.logged("the signature is not right"):
                r.report("github", "ok", f'the keys of GitHub\'s issuer were read (key {kid}); a token with that key id signed by us is 401, "the signature is not right"')
            else:
                r.report("github", "FAILED", f"code={c} {r.details(1)}")
        server.shutdown()
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
