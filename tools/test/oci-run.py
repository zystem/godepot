#!/usr/bin/env python3
"""The proof of step 4 of the plan, run against the program: the conformance suite of the OCI distribution specification, and the clients that are installed (crane, skopeo, helm, oras, cosign; docker if
its daemon takes a registry on plain HTTP). It needs the stand of blobgate-stand.py started and its variables set:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/oci-run.py

It builds the program, starts it on port 18190, runs what it finds, prints one line for each, and stops the program. The suite is downloaded (and built) once into $GODEPOT_OCI_CACHE (default
$TMPDIR/godepot-oci-cache), at the commit named below. It exits 1 when anything that ran failed.
"""
import os
import re
import shutil
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, basic, cmd, tail, which  # noqa: E402

SPEC_COMMIT = "a139cc423184af6078077b9b7ee336eddbd03f8f"  # v1.1.1 of github.com/opencontainers/distribution-spec


def main() -> int:
    cache = Path(os.environ.get("GODEPOT_OCI_CACHE") or (os.environ.get("TMPDIR") or "/tmp") + "/godepot-oci-cache")
    settings = {"repositories": [{"name": "conf", "format": "oci", "kind": "hosted"}, {"name": "reg", "format": "oci", "kind": "hosted"}], "grants": []}
    with Run("oci-run", 18190, 0, width=12) as r:
        r.serve(settings, "ocirun", health="/v2/")
        acct, token, host = r.account, r.token, f"127.0.0.1:{r.port}"
        w = r.work

        # 1. The conformance suite, all four groups.
        if which("git"):
            test = cache / "conformance.test"
            if not os.access(test, os.X_OK):
                cache.mkdir(parents=True, exist_ok=True)
                shutil.rmtree(cache / "spec", ignore_errors=True)
                ok = (cmd(["git", "clone", "-q", "https://github.com/opencontainers/distribution-spec", str(cache / "spec")])[0] == 0
                      and cmd(["git", "-C", str(cache / "spec"), "checkout", "-q", SPEC_COMMIT])[0] == 0
                      and cmd(["go", "test", "-c", "-o", str(test)], cwd=cache / "spec" / "conformance")[0] == 0)
                if not ok:
                    test.unlink(missing_ok=True)
            if os.access(test, os.X_OK):
                env = {**os.environ, "OCI_ROOT_URL": r.base, "OCI_NAMESPACE": "conf/test", "OCI_CROSSMOUNT_NAMESPACE": "conf/other", "OCI_USERNAME": acct, "OCI_PASSWORD": token,
                       "OCI_TEST_PULL": "1", "OCI_TEST_PUSH": "1", "OCI_TEST_CONTENT_DISCOVERY": "1", "OCI_TEST_CONTENT_MANAGEMENT": "1", "OCI_REPORT_DIR": "none", "OCI_HIDE_SKIPPED_WORKFLOWS": "1"}
                _, out = cmd([str(test)], cwd=cache, env=env)
                out = re.sub(r"\x1b\[[0-9;]*m", "", out)
                lines = [l for l in out.splitlines() if re.search(r"Passed.*Failed", l)]
                line = lines[-1] if lines else ""
                if " 0 Failed" in line:
                    r.report("conformance", "ok", line.lstrip())
                else:
                    r.report("conformance", "FAILED", line or "no result")
            else:
                r.report("conformance", "skipped", "the suite could not be fetched or built")
        else:
            r.report("conformance", "skipped", "git is not installed")

        docker_dir = w / "docker"
        docker_dir.mkdir()
        (docker_dir / "config.json").write_text('{"auths":{"%s":{"auth":"%s"}}}\n' % (host, basic(acct, token).split()[1]))
        env = {**os.environ, "DOCKER_CONFIG": str(docker_dir)}

        def run(argv: list[str], **kw) -> tuple[int, str]:
            return cmd(argv, env=env, **kw)

        # 2. The clients. Each pushes, pulls and compares.
        if which("crane"):
            rc, e = run(["crane", "copy", "alpine:3.20", f"{host}/reg/crane/alpine:3.20", "--insecure"])
            _, dst = run(["crane", "digest", f"{host}/reg/crane/alpine:3.20", "--insecure"])
            _, src = run(["crane", "digest", "alpine:3.20"])
            if rc == 0 and dst.strip() == src.strip() != "":
                r.report("crane", "ok", "copy of alpine:3.20 in, the digest of the tag is the same as at the source")
            else:
                r.report("crane", "FAILED", tail(e + dst, 1))
        else:
            r.report("crane", "skipped", "not installed")

        if which("skopeo"):
            rc, e = run(["skopeo", "copy", "--dest-tls-verify=false", "--dest-creds", f"{acct}:{token}", "docker://alpine:3.19", f"docker://{host}/reg/skopeo/alpine:3.19"])
            if rc == 0:
                rc, e = run(["skopeo", "copy", "--src-tls-verify=false", "--src-creds", f"{acct}:{token}", f"docker://{host}/reg/skopeo/alpine:3.19", f"oci:{w}/layout:alpine"])
            if rc == 0:
                r.report("skopeo", "ok", "copy of alpine:3.19 in and out")
            else:
                r.report("skopeo", "FAILED", tail(e, 1))
        else:
            r.report("skopeo", "skipped", "not installed")

        if which("helm"):
            steps = [(["helm", "create", "chart"], None), (["helm", "package", "chart"], None),
                     (["helm", "registry", "login", host, "-u", acct, "--password-stdin", "--plain-http"], token),
                     (["helm", "push", "chart-0.1.0.tgz", f"oci://{host}/reg/charts", "--plain-http"], None)]
            rc, e = 0, ""
            for argv, stdin in steps:
                rc, e = run(argv, cwd=w, input=stdin)
                if rc != 0:
                    break
            if rc == 0:
                (w / "pulled").mkdir()
                rc, e = run(["helm", "pull", f"oci://{host}/reg/charts/chart", "--version", "0.1.0", "--plain-http", "-d", "pulled"], cwd=w)
            if rc == 0 and (w / "pulled/chart-0.1.0.tgz").read_bytes() == (w / "chart-0.1.0.tgz").read_bytes():
                r.report("helm", "ok", "a chart pushed and pulled, the file is the same")
            else:
                r.report("helm", "FAILED", tail(e, 1))
        else:
            r.report("helm", "skipped", "not installed")

        oras = which("oras")
        if oras:
            (w / "art.txt").write_text("artifact\n")
            (w / "note.txt").write_text("note\n")
            auth = ["--plain-http", "-u", acct, "--password-stdin"]
            rc, e = 0, ""
            out = ""
            for argv in ([oras, "push", *auth, f"{host}/reg/art:v1", "art.txt:text/plain"],
                         [oras, "attach", *auth, "--artifact-type", "application/vnd.example.note", f"{host}/reg/art:v1", "note.txt:text/plain"],
                         [oras, "discover", *auth, f"{host}/reg/art:v1"],
                         [oras, "pull", *auth, f"{host}/reg/art:v1", "-o", "out"]):
                rc, out = run(argv, cwd=w, input=token + "\n")
                if rc != 0:
                    e = out
                    break
                if argv[1] == "discover" and "application/vnd.example.note" not in out:
                    rc, e = 1, "the note is not found by the referrers API"
                    break
            if rc == 0 and (w / "out/art.txt").read_bytes() == (w / "art.txt").read_bytes():
                r.report("oras", "ok", "an artifact pushed, a note attached (found by the referrers API), pulled")
            else:
                r.report("oras", "FAILED", tail(e, 1))
        else:
            r.report("oras", "skipped", "not installed")

        if which("cosign") and which("crane"):
            cenv = {**env, "COSIGN_PASSWORD": ""}
            ref = f"{host}/reg/signed/alpine:3.20"
            steps = [["cosign", "generate-key-pair"], ["crane", "copy", "alpine:3.20", ref, "--insecure"],
                     ["cosign", "sign", "--yes", "--key", "cosign.key", "--allow-insecure-registry", "--tlog-upload=false", ref],
                     ["cosign", "verify", "--key", "cosign.pub", "--allow-insecure-registry", "--insecure-ignore-tlog", ref]]
            rc, e = 0, ""
            for argv in steps:
                rc, e = cmd(argv, cwd=w, env=cenv)
                if rc != 0:
                    break
            if rc == 0:
                r.report("cosign", "ok", "an image signed with a key and verified")
            else:
                r.report("cosign", "FAILED", tail(e, 1))
        else:
            r.report("cosign", "skipped", "cosign or crane is not installed")

        if which("docker") and run(["docker", "info"])[0] == 0:
            rc, e = run(["docker", "login", host, "-u", acct, "--password-stdin"], input=token)
            if rc == 0:
                run(["docker", "pull", "-q", "alpine:3.20"])
                run(["docker", "tag", "alpine:3.20", f"{host}/reg/docker/alpine:d1"])
                rc, e = run(["docker", "push", "-q", f"{host}/reg/docker/alpine:d1"])
                if rc == 0:
                    rc, e = run(["docker", "rmi", f"{host}/reg/docker/alpine:d1"])
                if rc == 0:
                    rc, e = run(["docker", "pull", "-q", f"{host}/reg/docker/alpine:d1"])
                if rc == 0:
                    r.report("docker", "ok", "push, remove and pull")
                else:
                    r.report("docker", "FAILED", tail(e, 1))
            else:
                r.report("docker", "skipped", f"the daemon does not take {host} on plain HTTP (add it to insecure-registries): {tail(e, 1)}")
        else:
            r.report("docker", "skipped", "not installed or no daemon")
        if which("podman"):
            steps = [(["podman", "pull", "-q", "alpine:3.20"], None), (["podman", "tag", "alpine:3.20", f"{host}/reg/podman/alpine:p1"], None),
                     (["podman", "login", "--tls-verify=false", host, "-u", acct, "--password-stdin"], token),
                     (["podman", "push", "-q", "--tls-verify=false", f"{host}/reg/podman/alpine:p1"], None),
                     (["podman", "rmi", f"{host}/reg/podman/alpine:p1"], None),
                     (["podman", "pull", "-q", "--tls-verify=false", f"{host}/reg/podman/alpine:p1"], None)]
            rc, e = 0, ""
            for argv, stdin in steps:
                rc, e = cmd(argv, input=stdin)
                if rc != 0:
                    break
            if rc == 0:
                r.report("podman", "ok", "push, remove and pull")
            else:
                r.report("podman", "FAILED", tail(e, 1))
        else:
            r.report("podman", "skipped", "not installed")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
