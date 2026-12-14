#!/usr/bin/env python3
"""What the tests need on this machine, started and stopped by one command.

  a rqlite cluster of three nodes for godepot (127.0.0.1:24801), and a blobgate (127.0.0.1:24803) with a rqlite cluster of its own (127.0.0.1:24802), two nodes that are directories, one store
  with dedup "tenant". Each cluster is reached through one address that sends each connection to a ready node in turn, as a Service of Kubernetes does (tools/rqcluster): never a single
  rqlite node, which has no forwarding to a leader and no election.

blobgate is the image BLOBGATE_IMAGE (for example ghcr.io/zystem/blobgate:0.18.0), or the program BLOBGATE_BIN (or `blobgate` in the PATH).

  eval "$(tools/test/blobgate-stand.py start)"   starts them, and prints the `export` of the GODEPOT_* variables the tests read (what else it says goes to the standard error)
  tools/test/blobgate-stand.py stop              stops and removes them
  tools/test/blobgate-stand.py kill-blobgate     kill -9 of the program of blobgate (not the image), as a power cut would
  tools/test/blobgate-stand.py start-blobgate    starts it again, on the same database and the same nodes

Settings, all in the environment:
  GODEPOT_STAND_PORT           the first of the three ports of the stand (godepot's rqlite, blobgate's rqlite, blobgate), 24801 when it is not set; below 32768, out of the kernel's own range
  GODEPOT_STAND_DIR            where the stand keeps its files (default $TMPDIR/godepot-bg-stand, or /tmp/godepot-bg-stand)
  GODEPOT_STAND_BLOBGATE_ENV   more settings for blobgate, separated by spaces (BLOBGATE_THREADS=64)
  GODEPOT_STAND_NODES=1        one node of the store, for the tests that write a lot (the program only, not the image)
When GITHUB_ENV is set, `start` also adds the variables to that file, for the next steps of a workflow.

No shell is used: processes are started with a list of arguments, files and HTTP are the language's own.
"""
import json
import os
import shutil
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

TENANT, SECRET, ADMIN, SEAL = "godepot", "a-godepot-secret-16-chars", "an-admin-token-16-chars", "a-seal-key-16-chars-long"
CONTAINER = "godepot-stand-bg"
REPO = Path(__file__).resolve().parents[2]


def say(msg: str) -> None:
    print(f"blobgate-stand: {msg}", file=sys.stderr)


class Stand:
    def __init__(self) -> None:
        raw = os.environ.get("GODEPOT_STAND_PORT") or "24801"
        try:
            base = int(raw)
        except ValueError:
            base = -1
        if not (1024 <= base and base + 2 < 32768):
            say(f"GODEPOT_STAND_PORT={raw}: the three ports must be from 1024 to 32767")
            sys.exit(2)
        self.rq, self.bg_rq, self.port = base, base + 1, base + 2
        self.dir = Path(os.environ.get("GODEPOT_STAND_DIR") or (os.environ.get("TMPDIR") or "/tmp") + "/godepot-bg-stand")
        self.blobgate_env = {
            "BLOBGATE_RQLITE_URL": f"http://127.0.0.1:{self.bg_rq}",
            "BLOBGATE_PORT": str(self.port),
            "BLOBGATE_SHIM_PORT": "0",
            "BLOBGATE_TENANTS": f"{TENANT}={SECRET}",
            "BLOBGATE_ADMIN_TOKEN": ADMIN,
            "BLOBGATE_SEAL_KEY": SEAL,
        }
        for word in (os.environ.get("GODEPOT_STAND_BLOBGATE_ENV") or "").split():
            key, sep, value = word.partition("=")
            if not sep or not key:
                say(f"GODEPOT_STAND_BLOBGATE_ENV: {word!r} is not NAME=VALUE")
                sys.exit(2)
            self.blobgate_env[key] = value

    # -- processes ----------------------------------------------------------------------------------------------------------------------------------

    def spawn(self, argv: list[str], log: Path, env: dict[str, str] | None = None) -> subprocess.Popen:
        """A process that stays when this one ends: its own session, and no inherited standard output (a caller that reads ours would wait for it)."""
        f = open(log, "ab")
        try:
            return subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.STDOUT, env=env, start_new_session=True)
        finally:
            f.close()

    def pid_of(self, name: str) -> int | None:
        try:
            return int((self.dir / name).read_text().strip())
        except (OSError, ValueError):
            return None

    @staticmethod
    def alive(pid: int) -> bool:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        # a zombie answers kill 0: look at its state
        try:
            return Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[0] != "Z"
        except (OSError, IndexError):
            return False

    @staticmethod
    def wait_for(url: str, tries: int = 90) -> None:
        for _ in range(tries):
            try:
                with urllib.request.urlopen(url, timeout=2) as r:
                    if r.status < 400:
                        return
            except (urllib.error.URLError, OSError):
                pass
            time.sleep(0.5)
        say(f"{url} does not answer")
        sys.exit(1)

    def launch_program(self) -> None:
        """Starts the program of blobgate (not the image) and records its pid."""
        found = os.environ.get("BLOBGATE_BIN") or shutil.which("blobgate") or ""
        if not found or not os.access(found, os.X_OK):
            say("set BLOBGATE_IMAGE or BLOBGATE_BIN")
            sys.exit(1)
        p = self.spawn([found], self.dir / "blobgate.log", {**os.environ, **self.blobgate_env})
        (self.dir / "pid").write_text(f"{p.pid}\n")

    # -- the commands -------------------------------------------------------------------------------------------------------------------------------

    def start(self) -> None:
        self.stop()
        for d in ("n1", "n2", "p1"):
            (self.dir / d).mkdir(parents=True, exist_ok=True)
        # the rqlite image is the one of internal/rqtest (rqtest.Image)
        built = subprocess.run(["go", "build", "-o", str(self.dir / "rqcluster"), "./tools/rqcluster"], cwd=REPO)
        if built.returncode != 0:
            say("go build of tools/rqcluster failed")
            sys.exit(1)
        procs = {}
        for p in (self.rq, self.bg_rq):
            procs[p] = self.spawn([str(self.dir / "rqcluster"), "-nodes", "3", "-listen", f"127.0.0.1:{p}"], self.dir / f"rqcluster-{p}.log")
            (self.dir / f"rqcluster-{p}.pid").write_text(f"{procs[p].pid}\n")
        for p, proc in procs.items():
            log = self.dir / f"rqcluster-{p}.log"
            line = ""
            for _ in range(240):
                line = next((l for l in log.read_text(errors="replace").splitlines() if l.startswith("rqlite: ")), "") if log.exists() else ""
                if line or proc.poll() is not None:
                    break
                time.sleep(0.5)
            if not line:
                say(f"the rqlite cluster at {p} did not start")
                print(log.read_text(errors="replace") if log.exists() else "", file=sys.stderr)
                sys.exit(1)
            print(line, file=sys.stderr)
        image = os.environ.get("BLOBGATE_IMAGE") or ""
        if image:
            if image.startswith("-"):
                say(f"BLOBGATE_IMAGE={image!r}: an image name does not begin with a dash")
                sys.exit(2)
            nodes = [{"remote": ":local:/data/n1"}, {"remote": ":local:/data/n2"}]
            plain = ":local:/data/p1"
            argv = ["docker", "run", "-d", "--name", CONTAINER, "--network", "host", "--read-only", "--tmpfs", "/data:rw,mode=1777,size=2g"]
            for k, v in self.blobgate_env.items():
                argv += ["-e", f"{k}={v}"]
            subprocess.run(argv + [image], check=True, stdout=subprocess.DEVNULL)
        else:
            nodes = [{"remote": f":local:{self.dir}/n1"}]
            # GODEPOT_STAND_NODES=1: one node, for the tests that write a lot
            if os.environ.get("GODEPOT_STAND_NODES") != "1":
                nodes.append({"remote": f":local:{self.dir}/n2"})
            plain = f":local:{self.dir}/p1"
            self.launch_program()
        self.wait_for(f"http://127.0.0.1:{self.port}/readyz")
        self.put_store("main", {"kind": "mirror", "default": True, "dedup": "tenant", "nodes": nodes})
        # a store that cannot link, for the test that says so
        self.put_store("plain", {"kind": "mirror", "nodes": [{"remote": plain}]})
        env = {
            "GODEPOT_RQLITE_URL": f"http://127.0.0.1:{self.rq}",
            "GODEPOT_BLOBGATE_URL": f"http://127.0.0.1:{self.port}",
            "GODEPOT_BLOBGATE_TENANT": TENANT,
            "GODEPOT_BLOBGATE_SECRET": SECRET,
            "GODEPOT_BLOBGATE_STORE": "main",
            "GODEPOT_SEAL_KEY_FILE": str(self.dir / "seal.key"),
        }
        print("export " + " ".join(f"{k}={v}" for k, v in env.items()))
        if github_env := os.environ.get("GITHUB_ENV"):
            with open(github_env, "a") as f:
                f.write("".join(f"{k}={v}\n" for k, v in env.items()))

    def put_store(self, name: str, body: dict) -> None:
        req = urllib.request.Request(
            f"http://127.0.0.1:{self.port}/v1/admin/stores/{name}",
            data=json.dumps(body).encode(),
            method="PUT",
            headers={"Authorization": f"Bearer {ADMIN}"},
        )
        try:
            with urllib.request.urlopen(req, timeout=30):
                pass
        except urllib.error.HTTPError as e:
            say(f"the store {name}: {e.code} {e.read().decode(errors='replace')}")
            sys.exit(1)

    def stop(self) -> None:
        pid = self.pid_of("pid")
        if pid:
            try:
                os.kill(pid, signal.SIGTERM)
            except OSError:
                pass
        for f in sorted(self.dir.glob("rqcluster-*.pid")) if self.dir.exists() else []:
            pid = self.pid_of(f.name)
            if not pid:
                continue
            try:
                os.kill(pid, signal.SIGTERM)
            except OSError:
                continue
            # rqcluster removes its containers when it ends
            for _ in range(40):
                if not self.alive(pid):
                    break
                time.sleep(0.25)
        try:
            subprocess.run(["docker", "rm", "-f", CONTAINER], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        except FileNotFoundError:
            pass
        shutil.rmtree(self.dir, ignore_errors=True)

    def kill_blobgate(self) -> None:
        pid = self.pid_of("pid")
        if not pid:
            say("no program of blobgate was started by this stand (the image cannot be killed this way)")
            sys.exit(1)
        os.kill(pid, signal.SIGKILL)

    def start_blobgate(self) -> None:
        self.launch_program()
        self.wait_for(f"http://127.0.0.1:{self.port}/readyz")


def main(argv: list[str]) -> int:
    commands = {"start", "stop", "kill-blobgate", "start-blobgate"}
    if len(argv) != 2 or argv[1] not in commands:
        print(f"usage: {argv[0]} start|stop|kill-blobgate|start-blobgate", file=sys.stderr)
        return 2
    s = Stand()
    {"start": s.start, "stop": s.stop, "kill-blobgate": s.kill_blobgate, "start-blobgate": s.start_blobgate}[argv[1]]()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
