#!/usr/bin/env python3
"""The proof of cleanup and the trash (step 7 of the plan), run against the program with a real rqlite and blobgate: a raw repository with a policy that removes everything but what a pattern keeps, a
dry report, then the policy with enforce, run by the program itself in the background; the files are gone, the items are in the trash and still hold their bytes; one is restored, the rest are
emptied, and the bytes the report said would be freed are gone from the store. It needs the stand of blobgate-stand.py:

    eval "$(tools/test/blobgate-stand.py start)"
    tools/test/cleanup-run.py

It starts the program on port 18890 (metrics 18892), prints one line for each, and exits 1 when anything failed.
"""
import json
import os
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from harness import Run, http, suffix  # noqa: E402


def main() -> int:
    repo = f"files-{suffix()}"

    def settings(enforce: bool) -> dict:
        return {"repositories": [{"name": repo, "format": "raw", "kind": "hosted", "cleanup": {"enforce": enforce, "remove_older_days": 0, "keep": ["keep/**"]}}], "grants": [], "server": {"cleanup_seconds": 60}}

    with Run("cleanup-run", 18890, 18892, width=9, extra_env={"GODEPOT_COLLECT_SECONDS": "1", "GODEPOT_GRACE_SECONDS": "60"}) as r:
        r.serve(settings(False), "cleanrun", actions="read,write,delete,admin")
        auth = {"Authorization": f"Bearer {r.token}"}
        base = r.base

        def api(path: str):
            return http("GET", base + path, headers=auth)

        def code(method: str, path: str, body: bytes | None = None) -> int:
            return http(method, base + path, body, auth)[0]

        def live() -> int:
            q = json.dumps([["SELECT COALESCE(SUM(size),0) FROM blobs"]])
            _, out, _ = http("POST", os.environ["GODEPOT_RQLITE_URL"] + "/db/query?level=strong", q, {"Content-Type": "application/json"})
            return int(json.loads(out)["results"][0]["values"][0][0])

        files = {f"old/f{i}.bin": os.urandom(100000 * i) for i in (1, 2, 3)}
        files["keep/k.bin"] = os.urandom(50000)
        files["keep/dup-of-f1.bin"] = files["old/f1.bin"]  # the bytes of f1, kept by name
        for path, data in files.items():
            code("PUT", f"/repository/{repo}/{path}", data)
        dry = json.loads(api(f"/api/v1/repositories/{repo}/cleanup")[1])
        n, nbytes, freed = len(dry["remove"]), dry["bytes"], dry["freed"]
        if (n, nbytes, freed) == (3, 600000, 500000):
            r.report("dry", "ok", "the dry report names 3 files of 600000 bytes and says 500000 would be freed (f1's bytes are also kept as keep/dup-of-f1.bin)")
        else:
            r.report("dry", "FAILED", f"n={n} bytes={nbytes} freed={freed}")
        if code("GET", f"/repository/{repo}/old/f1.bin") != 200:
            r.report("dry", "FAILED", "the dry report removed a file")
        before = live()

        # Turn enforce on and let the program run the policy by itself.
        r.apply(settings(True))
        last = ""
        for _ in range(80):
            last = api(f"/api/v1/repositories/{repo}/cleanup?report=last")[1].decode(errors="replace")
            if '"enforced":true' in last:
                break
            time.sleep(1)
        gone = sum(1 for i in (1, 2, 3) if code("GET", f"/repository/{repo}/old/f{i}.bin") == 404)
        kept = code("GET", f"/repository/{repo}/keep/k.bin")
        items = json.loads(api(f"/api/v1/trash?repository={repo}")[1])
        time.sleep(3)
        if '"enforced":true' in last and gone == 3 and kept == 200 and len(items["items"]) == 3 and live() == before:
            r.report("enforce", "ok", "the program ran the policy by itself: 3 files gone, keep/ kept, 3 items in the trash, no byte freed yet")
        else:
            r.report("enforce", "FAILED", f"enforced? gone={gone} kept={kept} items={len(items['items'])} live={live()} before={before}")

        # Restore f2 with the API, and see it back, byte for byte.
        rid = [i["id"] for i in items["items"] if i["name"].endswith("f2.bin")][0]
        rc = code("POST", f"/api/v1/trash/{rid}/restore")
        back = api(f"/repository/{repo}/old/f2.bin")[1]
        if rc == 200 and back == files["old/f2.bin"]:
            r.report("restore", "ok", "f2.bin came back from the trash, equal to what was written")
        else:
            r.report("restore", "FAILED", f"rc {rc}")

        # Empty the rest; after the grace time the bytes go: 500000 - 200000 (f2 is back) = 300000 (f1 is kept by its twin).
        for i in json.loads(api(f"/api/v1/trash?repository={repo}")[1])["items"]:
            code("DELETE", f"/api/v1/trash/{i['id']}")
        for _ in range(90):
            if before - live() == 300000:
                break
            time.sleep(1)
        if before - live() == 300000:
            r.report("freed", "ok", "the trash emptied: 300000 bytes gone from the store (f3); f1 stays held by its kept twin, f2 is back")
        else:
            r.report("freed", "FAILED", f"freed {before - live()}")
    return r.exit_code


if __name__ == "__main__":
    sys.exit(main())
