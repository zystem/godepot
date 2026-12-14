"""What the *-run.py scripts of tools/test share: build the program, start it on a port of its own with the stand's database and blobgate, make accounts and tokens, give it its settings with the API,
run real clients, print one line for each proof, clean up. Nothing here uses a shell: a program is started with a list of arguments, HTTP and files are Python's own, and only what Python cannot
do (the real clients, `go build`, `openssl`) is run as a program.

    from harness import Run
    with Run("go-run", port=18490, mport=18492, width=8) as r:
        r.serve(settings={...}, account="gorun", actions="read,write,delete")
        r.report("hosted", "ok", "what was shown")
    sys.exit(r.exit_code)

The stand (tools/test/blobgate-stand.py) must be started and its variables set (GODEPOT_RQLITE_URL, GODEPOT_BLOBGATE_URL, ...).
"""
import base64
import json
import os
import random
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]


class Failed(Exception):
    """A step that the script cannot go on without."""


def suffix() -> str:
    """A number for the names of a run: the stand keeps what an earlier run made, and a run must start cold."""
    return f"{random.randrange(10**4, 10**9)}"


def b64url(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def basic(user: str, password: str) -> str:
    return "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()


def http(method: str, url: str, body: bytes | str | None = None, headers: dict[str, str] | None = None, timeout: float = 60):
    """One request. Returns (status, body, headers); status 0 when nothing answered (what curl calls 000). An HTTP error is an answer, not an exception."""
    data = body.encode() if isinstance(body, str) else body
    req = urllib.request.Request(url, data=data, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(), dict(r.headers)
    except urllib.error.HTTPError as e:
        return e.code, e.read(), dict(e.headers)
    except (urllib.error.URLError, OSError, TimeoutError):
        return 0, b"", {}


def reachable(url: str, timeout: float = 10) -> bool:
    """Whether the address answers with a success (curl -sf)."""
    status, _, _ = http("GET", url, timeout=timeout)
    return 200 <= status < 400


def port_in_use(port: int) -> bool:
    with socket.socket() as s:
        s.settimeout(0.5)
        return s.connect_ex(("127.0.0.1", port)) == 0


def which(name: str) -> str | None:
    return shutil.which(name)


def need_stand() -> None:
    for k in ("GODEPOT_RQLITE_URL", "GODEPOT_BLOBGATE_URL"):
        if not os.environ.get(k):
            print(f"run the stand first: eval \"$(tools/test/blobgate-stand.py start)\" ({k} is not set)", file=sys.stderr)
            sys.exit(1)


def cmd(argv: list[str], cwd: Path | str | None = None, env: dict[str, str] | None = None, input: str | bytes | None = None, timeout: float | None = None) -> tuple[int, str]:
    """Runs a program (no shell) and returns (exit code, its output with the error output after it). 127 when the program is not there."""
    try:
        p = subprocess.run(argv, cwd=cwd, env=env, input=input.encode() if isinstance(input, str) else input, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=timeout)
    except FileNotFoundError:
        return 127, f"{argv[0]}: not found"
    except subprocess.TimeoutExpired as e:
        return 124, (e.stdout or b"").decode(errors="replace") + "\n(timed out)"
    return p.returncode, p.stdout.decode(errors="replace")


def cmd2(argv: list[str], cwd: Path | str | None = None, env: dict[str, str] | None = None, input: str | bytes | None = None, timeout: float | None = None) -> tuple[int, str, str]:
    """Like cmd, but the standard output and the error output apart: (exit code, output, error output)."""
    try:
        p = subprocess.run(argv, cwd=cwd, env=env, input=input.encode() if isinstance(input, str) else input, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
    except FileNotFoundError:
        return 127, "", f"{argv[0]}: not found"
    except subprocess.TimeoutExpired:
        return 124, "", "(timed out)"
    return p.returncode, p.stdout.decode(errors="replace"), p.stderr.decode(errors="replace")


def tail(text: str, n: int = 2) -> str:
    """The last n lines on one line, for a report."""
    return " ".join(text.strip().splitlines()[-n:])


def rmtree(path: Path) -> None:
    """Removes a tree that may hold read-only files (a module cache of Go)."""
    for root, dirs, files in os.walk(path):
        for n in dirs + files:
            p = os.path.join(root, n)
            if os.path.islink(p):
                continue
            try:
                os.chmod(p, 0o700 if os.path.isdir(p) else 0o600)
            except OSError:
                pass
    shutil.rmtree(path, ignore_errors=True)


class Run:
    """One run of a script: a work directory, the program built into it, and the program serving."""

    def __init__(self, name: str, port: int, mport: int, width: int = 8, extra_env: dict[str, str] | None = None):
        need_stand()
        self.name, self.port, self.mport, self.width = name, port, mport, width
        self.fail = 0
        self.proc: subprocess.Popen | None = None
        self.work = Path(tempfile.mkdtemp(prefix=f"godepot-{name}-"))
        self.env = {**os.environ, "GODEPOT_PORT": str(port), "GODEPOT_METRICS_PORT": str(mport), **(extra_env or {})}
        self.base = f"http://127.0.0.1:{port}"
        self.bin = self.work / "godepot"
        self.log = self.work / "serve.log"
        self.token = ""
        self.account = ""
        self.build("./cmd/godepot", self.bin)

    # -- the program ---------------------------------------------------------------------------------------------------------------------------------

    def __enter__(self) -> "Run":
        return self

    def __exit__(self, *exc) -> None:
        self.close()

    def close(self) -> None:
        if self.proc and self.proc.poll() is None:
            self.proc.send_signal(signal.SIGTERM)
            try:
                self.proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                self.proc.kill()
        rmtree(self.work)

    @property
    def exit_code(self) -> int:
        return 1 if self.fail else 0

    @property
    def pid(self) -> int:
        assert self.proc is not None
        return self.proc.pid

    def build(self, package: str, out: Path) -> None:
        rc, text = cmd(["go", "build", "-o", str(out), package], cwd=REPO)
        if rc != 0:
            print(f"{self.name}: go build {package} failed:\n{text}", file=sys.stderr)
            sys.exit(1)

    def godepot(self, *args: str, input: str | None = None, env: dict[str, str] | None = None) -> tuple[int, str]:
        return cmd([str(self.bin), *args], env={**self.env, **(env or {})}, input=input)

    def stdout_of(self, *args: str, input: str | None = None) -> tuple[int, str]:
        """The standard output only (a token is printed there, and the audit line and the rest go to the standard error)."""
        p = subprocess.run([str(self.bin), *args], env=self.env, input=input.encode() if input else None, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        return p.returncode, p.stdout.decode(errors="replace").strip()

    def need(self, what: str, rc: int, text: str = "") -> None:
        if rc != 0:
            print(f"{self.name}: {what} failed: {text}", file=sys.stderr)
            self.close()
            sys.exit(1)

    def migrate(self) -> None:
        rc, text = self.godepot("migrate")
        self.need("migrate", rc, text)

    def new_account(self, name: str, admin: bool = False, robot: bool = False) -> None:
        args = ["new-account", name] + (["-admin"] if admin else []) + (["-robot"] if robot else [])
        rc, text = self.godepot(*args)
        self.need("the account could not be made", rc, text)

    def new_token(self, account: str, actions: str, life: str = "24h", repositories: str = "*") -> str:
        rc, tok = self.stdout_of("new-token", account, "-life", life, "-repositories", repositories, "-actions", actions)
        self.need("the token could not be made", rc, tok)
        return tok

    def start(self, health: str = "/healthz", env: dict[str, str] | None = None) -> None:
        """Starts `serve` and waits until it answers (any answer is one)."""
        f = open(self.log, "ab")
        self.proc = subprocess.Popen([str(self.bin), "serve"], env={**self.env, **(env or {})}, stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.STDOUT)
        f.close()
        for _ in range(50):
            if http("GET", self.base + health, timeout=2)[0] != 0:
                return
            time.sleep(0.2)

    def serve(self, settings: dict | None, account: str, actions: str = "read,write,delete", health: str = "/healthz", life: str = "24h") -> None:
        """The usual start: migrate, an admin account and its token, the program, the settings."""
        self.migrate()
        self.account = f"{account}-{suffix()}"
        self.new_account(self.account, admin=True)
        self.token = self.new_token(self.account, actions, life)
        self.start(health)
        if settings is not None:
            self.apply(settings)

    # -- the settings --------------------------------------------------------------------------------------------------------------------------------

    def apply(self, settings: dict) -> None:
        """Gives the running program its settings, one call of the API for each thing (docs/settings.md). The lists are "repositories", "grants", "issuers" and "trusts"; "ldap" and "server" are objects.
        It makes an admin account of its own for the calls."""
        admin = f"apply-{suffix()}"
        rc, text = self.godepot("new-account", admin, "-admin")
        self.need("apply: the account", rc, text)
        rc, token = self.stdout_of("new-token", admin, "-life", "1h", "-repositories", "*", "-actions", "admin")
        self.need("apply: the token", rc, token)

        def put(address: str, body: dict) -> None:
            status, out, _ = http("PUT", f"{self.base}/api/v1/{address}", json.dumps(body), {"Authorization": f"Bearer {token}"})
            if status != 200:
                print(f"apply: PUT {address}: {out.decode(errors='replace')} ({status})", file=sys.stderr)
                self.close()
                sys.exit(1)

        for o in ("server", "ldap"):
            if settings.get(o):
                put(o, settings[o])
        repos = settings.get("repositories") or []
        for r in [r for r in repos if r.get("kind") != "group"] + [r for r in repos if r.get("kind") == "group"]:  # a group comes after what it holds
            put(f"repositories/{r['name']}", r)
        for i in settings.get("issuers") or []:
            put(f"issuers/{i['name']}", i)
        for n, t in enumerate(settings.get("trusts") or []):
            t = {**t, "name": t.get("name") or f"trust{n + 1}"}
            put(f"trusts/{t['name']}", t)
        groups: dict[tuple, list] = {}
        for g in settings.get("grants") or []:
            groups.setdefault((g.get("account"), g.get("group")), []).append({k: v for k, v in g.items() if k not in ("account", "group")})
        for (account, group), rights in groups.items():
            who = "groups" if group else "accounts"
            put(f"{who}/{urllib.parse.quote(group or account, safe='')}/rights", {"rights": rights})

    # -- looking and reporting -----------------------------------------------------------------------------------------------------------------------

    def metric(self, name: str, repo: str) -> str | None:
        """The value of name{repo="..."} on the metrics port, or None when it is not there."""
        _, body, _ = http("GET", f"http://127.0.0.1:{self.mport}/metrics")
        key = f'{name}{{repo="{repo}"}}'
        for line in body.decode(errors="replace").splitlines():
            if line.startswith(key):
                return line.split()[1] if len(line.split()) > 1 else None
        return None

    def report(self, name: str, status: str, detail: str) -> None:
        print(f"{name:<{self.width}} {status:<8} {detail}", flush=True)
        if status not in ("ok", "skipped"):
            self.fail = 1

    def logged(self, text: str) -> bool:
        return text in self.log.read_text(errors="replace") if self.log.exists() else False

    def details(self, n: int = 2) -> str:
        """The last detail fields of the audit lines in the log of the program, for a failure."""
        found = re.findall(r'"detail":"[^"]*"', self.log.read_text(errors="replace")) if self.log.exists() else []
        return " ".join(found[-n:])
