#!/usr/bin/env python3
"""The proof of the format maven (step 6 of the plan), run against the program with the real client: `mvn deploy:deploy-file` sends a jar (a release, and a snapshot twice) to a group (it goes to the
group's write_to), `mvn dependency:get` takes them from the group; every other artifact, plugins included, goes through a proxy of Maven Central (the group is the mirror of everything), the
second time with an empty local repository sending nothing upstream; a claimed name is not asked of Central. It needs the stand of blobgate-stand.py, mvn and a JDK, and the network:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/maven-run.py

It starts the program on port 18790 (metrics 18792), prints one line for each, and exits 1 when anything that ran failed; what needs the network says skipped.
"""
import shutil
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, basic, cmd, http, reachable, suffix, tail, which  # noqa: E402

DEP = "org.apache.maven.plugins:maven-dependency-plugin:3.6.1:get"
DEPLOY = "org.apache.maven.plugins:maven-deploy-plugin:2.8.2:deploy-file"


def main() -> int:
    if not (which("mvn") and which("jar")):
        print("maven-run: mvn and a JDK (jar) are needed", file=sys.stderr)
        return 1
    sfx = suffix()
    mine, pub, allr = f"mine-{sfx}", f"central-{sfx}", f"all-{sfx}"
    settings = {"repositories": [
        {"name": mine, "format": "maven", "kind": "hosted"},
        {"name": pub, "format": "maven", "kind": "proxy", "upstream": {"url": "https://repo.maven.apache.org/maven2"}},
        {"name": allr, "format": "maven", "kind": "group", "members": [pub, mine], "write_to": mine, "claims": ["com/acme/"]}], "grants": []}
    with Run("maven-run", 18790, 18792, width=9) as r:
        r.serve(settings, "mvnrun")
        url = f"{r.base}/repository/{allr}/"
        # Every repository is the group: it is the mirror of everything, so the plugins come through it too.
        (r.work / "mvn-settings.xml").write_text(
            f"<settings>\n  <servers><server><id>gd</id><username>{r.account}</username><password>{r.token}</password></server></servers>\n"
            f"  <mirrors><mirror><id>gd</id><mirrorOf>*</mirrorOf><url>{url}</url></mirror></mirrors>\n</settings>\n")

        def mvnc(*args: str, repo: int = 1) -> tuple[int, str]:
            return cmd(["mvn", "-B", "-q", "-s", str(r.work / "mvn-settings.xml"), f"-Dmaven.repo.local={r.work / f'm2-{repo}'}", *args])

        auth = {"Authorization": basic(r.account, r.token)}
        demo = r.work / "Demo.java"
        jar = r.work / "demo.jar"

        def make_jar() -> None:
            cmd(["jar", "cf", "demo.jar", "Demo.java"], cwd=r.work)

        def deploy(version: str) -> tuple[int, str]:
            return mvnc(DEPLOY, f"-Dfile={jar}", "-DgroupId=com.acme", "-DartifactId=demo", f"-Dversion={version}", "-Dpackaging=jar", f"-Durl={url}", "-DrepositoryId=gd")

        # 1. A jar of ours, a release and a snapshot (twice), deployed to the group; resolved from it with an empty local repository.
        demo.write_text("class Demo {}\n")
        make_jar()
        rc, out = deploy("1.0")
        if rc != 0:
            errs = [l for l in out.splitlines() if "ERROR" in l or "Failed" in l][:3]
            r.report("hosted", "FAILED", f"deploy: {' '.join(errs)}")
        else:
            with open(demo, "a") as f:
                f.write("changed\n")
            make_jar()
            deploy("2.0-SNAPSHOT")
            time.sleep(1.2)
            with open(demo, "a") as f:
                f.write("again\n")
            make_jar()
            deploy("2.0-SNAPSHOT")
            rc2, _ = deploy("1.0")  # a release deployed again with other bytes is refused
            rc3, get1 = mvnc(DEP, "-Dartifact=com.acme:demo:1.0", "-Dtransitive=false", repo=2)
            rc4, _ = mvnc(DEP, "-Dartifact=com.acme:demo:2.0-SNAPSHOT", "-Dtransitive=false", repo=2)
            meta = http("GET", f"{url}com/acme/demo/maven-metadata.xml", headers=auth)[1].decode(errors="replace")
            snap = http("GET", f"{url}com/acme/demo/2.0-SNAPSHOT/maven-metadata.xml", headers=auth)[1].decode(errors="replace")
            if rc2 != 0 and rc3 == 0 and rc4 == 0 and "<release>1.0</release>" in meta and "<buildNumber>2</buildNumber>" in snap and (r.work / "m2-2/com/acme/demo/1.0/demo-1.0.jar").is_file():
                r.report("hosted", "ok", "mvn deploy:deploy-file sent 1.0 and 2.0-SNAPSHOT (twice) to the group; 1.0 again was refused; mvn dependency:get took both back; the metadata names release 1.0 and snapshot build 2")
            else:
                r.report("hosted", "FAILED", f"rc {rc2}/{rc3}/{rc4}; {tail(get1, 3)}")

        # 2. Everything else through the proxy of Maven Central, twice, the second time with an empty local repository.
        if reachable("https://repo.maven.apache.org/maven2/commons-io/commons-io/maven-metadata.xml"):
            args = [DEP, "-Dartifact=commons-io:commons-io:2.11.0", "-Dtransitive=false"]
            rc, c1 = mvnc(*args, repo=3)
            b = r.metric("godepot_upstream_requests_total", pub)
            shutil.rmtree(r.work / "m2-3", ignore_errors=True)
            rc2, c2 = mvnc(*args, repo=3)
            a = r.metric("godepot_upstream_requests_total", pub)
            if rc == 0 and rc2 == 0 and (r.work / "m2-3/commons-io/commons-io/2.11.0/commons-io-2.11.0.jar").is_file() and b is not None and b == a:
                r.report("proxy", "ok", f"the plugin and commons-io 2.11.0 came through the proxy of Maven Central, each file checked against its checksum file; again with an empty local repository: no request upstream ({b} in all)")
            else:
                errs = [l for l in (c1 + c2).splitlines() if "ERROR" in l][:3]
                r.report("proxy", "FAILED", f"rc {rc}/{rc2}, requests {b} -> {a}: {' '.join(errs)}")
            # 3. A claimed prefix: not found, and not asked.
            b = r.metric("godepot_upstream_requests_total", pub)
            rc, _ = mvnc(DEP, "-Dartifact=com.acme:internal:1.0", "-Dtransitive=false", repo=3)
            a = r.metric("godepot_upstream_requests_total", pub)
            if rc != 0 and b == a:
                r.report("group", "ok", "com.acme:internal is not found, and Maven Central was not asked (claimed prefix com/acme/)")
            else:
                r.report("group", "FAILED", f"rc {rc}; requests {b} -> {a}")
        else:
            r.report("proxy", "skipped", "Maven Central cannot be reached from here")
            r.report("group", "skipped", "Maven Central cannot be reached from here")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
