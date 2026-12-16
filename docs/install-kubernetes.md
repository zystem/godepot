# Install in a cluster

How-to. godepot in Kubernetes with its chart: two replicas, the records in a cluster of rqlite, the bytes in blobgate. About an hour the first time, most of it the two things godepot needs and does not bring: **a cluster of rqlite** and **a blobgate with a store**. What was run, and what was not, is the last section.

## What it needs

```
clients ──► Service godepot ──► 2 replicas of godepot ──► rqlite (3 nodes, its own)   the records
                                                     └──► blobgate ──► its stores     the bytes
```

| Needs | Why | This page |
|---|---|---|
| A **cluster of rqlite** of at least two nodes, three is the usual, **with foreign keys on (`-fk`, as the tests and the README run it; what happens without it was not tried)**, behind one Service that sends only to a node that is ready (`/readyz`) | godepot keeps its accounts, tokens, names and references there. A single node has no election and no forwarding to a leader, and godepot is tested only against clusters. **Its own** cluster: it does not share one with blobgate ([plan.md](plan.md), decided 2026-12-12) | step 1 |
| A **blobgate** with a **tenant** for godepot and a **store** with `dedup: "tenant"` | the bytes are kept there; godepot makes the key of a blob by a link, so the store must be able to link | step 2 |
| **Two secrets**: the tenant's secret in blobgate, and the seal key file | the first is how godepot proves itself to blobgate; the second seals the passwords of upstreams in the database ([secrets.md](secrets.md)) | step 3 |
| Helm 3 and `kubectl` | | |

The chart makes: a Deployment of two replicas with no volume (the key and the secret come from a Secret, read-only), a Service, a PodDisruptionBudget, and, when asked for, a ServiceMonitor and a NetworkPolicy. It makes no rqlite, no blobgate and no Ingress.

## 1. A cluster of rqlite

[examples/rqlite-cluster.yaml](examples/rqlite-cluster.yaml) is the one that was run: a StatefulSet of three nodes with a disk each (`1Gi`, the default storage class), a headless Service for the nodes to find each other, and the Service `rqlite` in front, which sends only to a ready node.

```bash
kubectl create namespace godepot
kubectl -n godepot apply -f docs/examples/rqlite-cluster.yaml
kubectl -n godepot get pods
```

```
NAME       READY   STATUS    RESTARTS   AGE
rqlite-0   1/1     Running   0          77s
rqlite-1   1/1     Running   0          75s
rqlite-2   1/1     Running   0          77s
```

(Lines of `service/… created` and `statefulset.apps/rqlite created` come first and are cut. 2026-12-13.) Its address for godepot is `http://rqlite:4001`. Use your own rqlite if you have one: what matters is in the table above.

## 2. blobgate, and a store that can link

Use blobgate's own chart (its page has every value) with a tenant for godepot, and register a store with `dedup: "tenant"`. The tenant's secret is any random text of at least 16 characters; make it once and keep it:

```bash
openssl rand -hex 24 > tenant-secret
helm -n godepot install blobgate oci://ghcr.io/zystem/charts/blobgate --version 0.18.0 \
  --set rqliteUrl=http://rqlite-blobgate:4001 --set replicas=2 \
  --set "secrets.tenants.godepot=$(cat tenant-secret)" --set secrets.adminToken=… --set secrets.sealKey=…
```

(blobgate needs **its own** rqlite, a second copy of the manifest of step 1 with other names, here `rqlite-blobgate`; `adminToken` and `sealKey` are blobgate's, see its page.) Then register the store, with the admin token, here through `kubectl port-forward svc/blobgate 18090`:

```bash
curl -s -X PUT localhost:18090/v1/admin/stores/main -H "Authorization: Bearer $BLOBGATE_ADMIN" \
  -d '{"kind":"mirror","default":true,"dedup":"tenant","nodes":[{"remote":":s3,provider=Other,endpoint='http://s3:9000',region=us-east-1,env_auth=false,access_key_id=KEY:blobs/b","secrets":{"secret_access_key":"…"}}]}'
```

The `nodes` are where the bytes go: an S3 bucket here, directories, SFTP, WebDAV and others in blobgate's page. godepot is told the store by name (`blobgate.store`, `main` here; empty means the store blobgate marks default). `godepot validate` stops with a message when the store cannot link.

## 3. The secrets

One Secret with two keys, made by you, kept out of the values of the release:

```bash
head -c 32 /dev/urandom | base64 > seal.key
kubectl -n godepot create secret generic godepot --from-file=blobgateSecret=tenant-secret --from-file=sealKey=seal.key
```

```
secret/godepot created
```

**Keep a copy of `seal.key` away from the copies of the database.** Without the file a restored database cannot open the passwords sealed in it ([backup.md](backup.md), [secrets.md](secrets.md)). Both replicas take the **same** file; no replica makes its own, because the file is in the Secret and the program makes a key only when there is none. To read it back from the cluster:

```bash
kubectl -n godepot get secret godepot -o jsonpath='{.data.sealKey}' | base64 -d > seal.key.copy
```

(`cmp seal.key seal.key.copy` printed nothing: the same bytes.)

## 4. godepot

From a clone of this repository (`charts/godepot`), until the first release that publishes the chart:

```bash
helm -n godepot upgrade --install godepot charts/godepot \
  --set image.tag=0.9.1 --set existingSecret=godepot \
  --set rqliteUrl=http://rqlite:4001 \
  --set blobgate.url=http://blobgate:18090 --set blobgate.tenant=godepot --set blobgate.store=main
```

The published chart (from 0.10.0 on; 0.10.0 was installed from `ghcr.io` with this command, `--dry-run=server` first, on 2026-12-14, see the end of the page). `--dry-run=server` first shows what would be made; the image tag of the chart is its own version:

```bash
helm -n godepot upgrade --install godepot oci://ghcr.io/zystem/charts/godepot --version 0.11.1 \
  --set existingSecret=godepot --set rqliteUrl=http://rqlite:4001 \
  --set blobgate.url=http://blobgate:18090 --set blobgate.tenant=godepot --set blobgate.store=main --dry-run=server
```

The first prints (2026-12-13; `Release "godepot" does not exist. Installing it now.` comes first):

```
NAME: godepot
STATUS: deployed
REVISION: 1
NOTES:
godepot dev is installed as godepot.

The Service is godepot.godepot-chart-test:18100, plain HTTP: tokens and passwords go in the clear inside the cluster.
It has no repository and no account yet: make the first admin account and its token with the commands of the program (docs/configuration.md), for example

  kubectl -n godepot exec deploy/godepot -- /godepot new-account admin -admin
```

(The run was in the namespace `godepot-chart-test`; this page writes `godepot`. Some lines are cut. `godepot dev` is the `appVersion` of a chart made by hand; a released chart says its version, and its `image.tag` is that version, so `--set image.tag` is needed only here.)

```bash
kubectl -n godepot get pods,svc -l app.kubernetes.io/name=godepot
```

```
NAME                           READY   STATUS    RESTARTS   AGE
pod/godepot-5c886d8bfd-8kkq2   1/1     Running   0          104s
pod/godepot-5c886d8bfd-vh6jk   1/1     Running   0          99s

NAME              TYPE        CLUSTER-IP    EXTERNAL-IP   PORT(S)               AGE
service/godepot   ClusterIP   100.87.12.6   <none>        18100/TCP,18101/TCP   6m57s
```

(From a later moment of the same run, with the metrics port, `18101`, switched on; without it only `18100` is there. `READY 1/1` means `/readyz` answers: the database, the seal key and the store are right.) The settings of the chart are in [charts/godepot/values.yaml](../charts/godepot/values.yaml), and a test fails when a setting of the program has no place in it.

## 5. The first account, a repository, a file

The first admin account is made with the commands of the program, run in a pod ([configuration.md](configuration.md)); the audit lines they print as JSON are cut here:

```bash
G="kubectl -n godepot exec deploy/godepot -- /godepot"
$G new-account ci-build -robot
$G new-account root -admin
$G new-token ci-build -life 24h -repositories files -actions read,write > token 2> token.err
$G new-token root -life 1h -repositories '*' -actions admin > admin-token 2>/dev/null
cat token.err
```

```
account ci-build (robot) made
account root (user) made
token 6d7ee6b4bdd8 for ci-build, valid until 2026-12-14T13:26:15Z. This is the only time it is shown; it is not kept.
```

(`token.err` held the audit line and this one; the audit line is cut. Each token is on the standard output, so it is in a file and not on the screen.) Then, through `kubectl -n godepot port-forward svc/godepot 18100`, the repository and the right of the robot, a file, and a read:

```bash
curl -s -X PUT -H "Authorization: Bearer $(cat admin-token)" localhost:18100/api/v1/repositories/files -d '{"format": "raw", "kind": "hosted"}'
curl -s -X PUT -H "Authorization: Bearer $(cat admin-token)" localhost:18100/api/v1/accounts/ci-build/rights -d '{"rights": [{"repositories": ["files"], "actions": ["read", "write"]}]}'
echo hello > hello.txt
curl -s -u x:$(cat token) -X PUT --data-binary @hello.txt -H "Content-Type: text/plain" localhost:18100/repository/files/docs/hello.txt
curl -s -u x:$(cat token) localhost:18100/repository/files/docs/hello.txt
curl -s -o /dev/null -w "no token: %{http_code}\n" localhost:18100/repository/files/docs/hello.txt
```

```
{"name":"files","format":"raw","kind":"hosted"}
{"rights":[{"repositories":["files"],"actions":["read","write"]}]}
{"path":"docs/hello.txt","sha256":"5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03","size":6}
hello
no token: 401
```

The clients (`docker`, `helm`, `go`, `pip`, `npm`, `mvn`) are in [oci-clients.md](oci-clients.md), [proxy-howto.md](proxy-howto.md) and the page of each format ([README](README.md)).

## Two replicas

Both serve every request, and **one of them leads**: it alone does the background work (the collector, the policies), by a lease in the database ([configuration.md](configuration.md), `GODEPOT_LEASE_SECONDS`, 120 s). To see which, switch the metrics port on (`--set config.metricsPort=18101`; **dangerous when it can be reached from outside the cluster**) and read `godepot_leader` of each pod (`1` on one, `0` on the other):

```
godepot-5446c6f8f8-l6fgn: godepot_leader 0
godepot-5446c6f8f8-xzvxf: godepot_leader 1
```

After a rollout or a restart **no replica may lead for a while**: in the first run both showed `0` about a minute after, and one showed `1` after two minutes. **Measured on 2026-12-15** (chart 0.11.1, two replicas, `kubectl rollout restart`, `godepot_leader` of each Pod read every 5 seconds): the old leader was gone and both new Pods showed `0` at 12 seconds, and one showed `1` at 62 seconds, so **about 50 seconds without a leader, one pass of the background work**. A new Pod tries for the lease at its first pass, at its start, and the old leader still holds it then; the next try is a pass later (every 60 s by default). The lease was taken before the 120 seconds of `GODEPOT_LEASE_SECONDS` had passed, so the leader that was stopped let go of it (this is read from the times, not from the code). In two other restarts the lease was free when the new Pod started (the old Pods showed `0`), and the new Pod led within 7 seconds. Serving does not wait for it. `maxUnavailable` is `0` and a PodDisruptionBudget keeps one pod up, so a rollout does not stop the service (a `drain` was not run): 112 requests in a row from a pod in the cluster, one every half second, all answered `200` while a pod was deleted and the Deployment restarted.

## HTTPS

Plain HTTP inside the cluster is the default, and godepot says so in its log. For HTTPS give a Secret of type `kubernetes.io/tls` (the certificate with its chain, and the key), and the chart sets the two settings of [tls.md](tls.md) and makes the probes HTTPS:

```bash
kubectl -n godepot create secret tls godepot-tls --cert=tls.crt --key=tls.key
helm -n godepot upgrade godepot charts/godepot --reuse-values --set tls.existingSecret=godepot-tls
```

After the rollout `curl -sk https://localhost:18100/readyz` (through the port-forward) printed `{"checks":{"database":"ok"},"status":"ready"}` and the log line said `"tls":true` (a self-signed certificate of one day, 2026-12-13). A changed Secret is taken with no restart once the kubelet has updated the mounted files (a minute or so): **not run**. An Ingress is yours to make; the chart makes none.

## Other things the chart takes

* **A users file** ([users-file.md](users-file.md)): `--set usersFileSecret=NAME`, a Secret with the key `users.yaml`. Run 2026-12-14: a user with a password hash and rights, and a robot with read rights only; the user wrote and read a file with the password, a wrong password was `401`, the robot's token (made with `write` too) was refused a write with `403`: the rights are the file's.
* **The passwords of upstreams and of the directory** ([secrets.md](secrets.md)): `env` and `envFrom` of the values, as in a container (`GODEPOT_CRED_*`). Run 2026-12-14: a proxy repository with `upstream.username` and `password_env: GODEPOT_CRED_UP`, the variable from a Secret with `valueFrom.secretKeyRef`: the file of an upstream that answers `401` with no password was read through it (`200`).
* **hsmgate** ([hsmgate.md](hsmgate.md)): `sealMode: hsmgate-rows`, `hsmgate.url`, `hsmgate.key`, `hsmgate.existingSecret`, `hsmgate.ca`, `hsmgate.secretSealed`. Run 2026-12-14 in a cluster ([hsmgate.md](hsmgate.md)): hsmgate's own chart 0.13.0 made the CA and the certificates, the Secret `hsmgate-client-demo` was copied to the namespace of godepot as `godepot-hsmgate` (`tls.crt`, `tls.key`, `ca.crt`), and the release moved to `sealMode=hsmgate-rows` with `hsmgate.secretSealed=true`: all three replicas ready.
* **Limits and times** (`config.graceSeconds`, `uploadTtlSeconds`, `collectSeconds`, `collectBatch`, `leaseSeconds`; `0` is the program's own default), `resources`, `podDisruptionBudget`, `networkPolicy` (`allowedFrom`), `serviceMonitor` (needs `config.metricsPort`), `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`. `helm template` renders each. **NetworkPolicy** run 2026-12-14 (Cilium): with `allowedFrom` naming one namespace, a Pod there got `200`, a Pod of another namespace got no answer, and so did the metrics port; **the ingress controller's namespace must be in `allowedFrom` too**, else the ingress gets no answer (it was listed, and the ingress answered `200`). **Not run:** the ServiceMonitor (that cluster has no Prometheus operator CRD, and the CRD is not ours to add there).

## Upgrade, and take it away

```bash
helm -n godepot upgrade godepot charts/godepot --reuse-values --set image.tag=X.Y.Z
helm -n godepot uninstall godepot
```

An upgrade is a rolling restart (`REVISION: 2` after the first; 2026-12-13, with the metrics port). The database is migrated by the first replica that starts; **take a copy of the database first** ([backup.md](backup.md)), and read the changelog for the version. `helm uninstall` removes what the chart made and **not** the Secret `godepot` you made, nor the rqlite and blobgate of steps 1 and 2: remove those on purpose, and the data in them is gone with them.

## What was run (2026-12-13, 2026-12-14) and what was not

**2026-12-14, the published chart.** The same cluster (`admin@home`), two namespaces of their own, removed afterwards: the manifest of step 1 in each, blobgate 0.18.0 from its chart with a store of one S3 node (`rclone serve s3`), then `helm upgrade --install godepot oci://ghcr.io/zystem/charts/godepot --version 0.10.0` as step 4 shows, **`--dry-run=server` first** (it pulled digest `sha256:6e771a1b…`, the digest `cosign` verified, and printed `STATUS: pending-install`), then without it: `godepot 0.10.0 is installed as godepot`, both replicas `1/1 Running` in the first 9 seconds, `godepot version` printed `godepot 0.10.0` (the image tag came from the chart), `/readyz` answered `{"checks":{"database":"ok"},"status":"ready"}`. The first account and a robot, a repository, the robot's rights, a write of `docs/hello.txt` and a read: the same `sha256` as in step 5 (`5891b5b5…`), and `401` with no token. **One thing seen:** the write made at once after the `PUT` of the rights was refused with `this token may not write here`, and the same write 8 seconds later passed (two replicas: the one that took the write had not yet read the new rights, which the settings page says takes about two seconds). A client that sets rights and writes at once should wait or retry. The requests were made from a Pod in the namespace, not through a port-forward.

Run on one cluster (Talos, Kubernetes 1.37.1, six nodes, `directpv` for the disks), in a namespace of its own that was removed afterwards: the manifest of step 1 twice (one cluster for godepot, one for blobgate); blobgate 0.18.0 from its published chart, two replicas, with a store of one S3 node (an `rclone serve s3` in a Pod, a bucket made with `rclone mkdir`, `dedup: "tenant"`); godepot 0.9.1 (the image) with this chart from its directory: both replicas ready on the first try; the first account, tokens, a repository, a write and a read; a rollout with the metrics port on; the pod deleted and the Deployment restarted under a loop of requests (112 answers, all `200`); `godepot_leader` of each pod; HTTPS with a self-signed certificate; the key read back from the Secret. `helm lint` and `helm template` run in CI for the chart, and `TestEverySettingIsInTheChart` (`cmd/godepot/chart_test.go`) fails when a setting of the program is not in it.

**Run on 2026-12-14, the chart 0.11.0 from `ghcr.io`** (the same cluster, `admin@home`, namespaces of their own, removed afterwards; blobgate 0.18.0 and an S3 node as above): the namespace of godepot **enforced the `restricted` Pod Security level** (the label `pod-security.kubernetes.io/enforce=restricted`): the manifest of step 1 and the chart were admitted; **three replicas**, all ready; HTTPS; the metrics port (`godepot_leader`: `0`, `0`, `1`); an **Ingress** made by hand (class `nginx`, `backend-protocol: HTTPS`, `proxy-body-size: 0`; the ingress controller of that cluster reached godepot through it; the requests were made through it, not through a port-forward); the users file, the `env` credential, the NetworkPolicy and hsmgate as the bullets above say; **a changed TLS Secret**: the Secret was replaced and the certificate that the replicas served was the new one 20 seconds later, with the same pods and no restart. **A load of 4 writers for two minutes through the ingress** (1118 files of 4 KiB, all `201`, none refused) while the **leader of rqlite was deleted** (20 s) and **another node 50 s later**: every acknowledged file read back with its bytes (0 wrong or missing), the rate fell from about 124 to about 60 writes in 10 seconds after the second deletion and was not looked into. **A disk of rqlite lost** (the claim and the pod of one node deleted): the node was ready again in about 12 seconds, writes and reads went on, `godepot verify` said every live blob has its bytes. **hsmgate stopped** and started again ([hsmgate.md](hsmgate.md)).

Three things seen:

* **A Pod of your own that runs `godepot` in the namespace of the Service `godepot` gets the variable `GODEPOT_PORT=tcp://…`** from Kubernetes (the service environment variables), and godepot reads `GODEPOT_PORT` as its port: "the settings are not right". The Pods of the chart set `GODEPOT_PORT` themselves, so they were not hit, and **from the release after 0.11.0 they also have `enableServiceLinks: false`**. For a Pod you make, set `enableServiceLinks: false` or `GODEPOT_PORT`.
* **A repository made with the API is known to the other replicas after a couple of seconds**: a `PUT` of its credential made at once answered `404` (the replica did not have the repository yet) and the same call a few seconds later `204`. As with rights ([configuration.md](configuration.md)).
* **The ingress controller must be in `allowedFrom`** of the NetworkPolicy, as said above.

**Run on 2026-12-15, the chart 0.11.1 from `ghcr.io`** (the same cluster, a namespace of its own with the `restricted` level, removed afterwards; three nodes of rqlite for godepot and three for blobgate from the manifest of step 1, blobgate 0.18.0 from its chart, an S3 node `rclone serve s3` 1.76.1, requests made from a Pod, no port-forward and no Ingress): `helm upgrade --install … --version 0.11.1 --dry-run=server` pulled digest `sha256:d5ebb3e7…` (the one `cosign` verified) and showed `enableServiceLinks: false` and the image `ghcr.io/zystem/godepot:0.11.1`; then the same without the dry run: both replicas `1/1`, `godepot version` printed `godepot 0.11.1`, `/readyz` answered `{"checks":{"database":"ok"},"status":"ready"}`. An account, a robot, a repository, the rights, a write of `docs/hello.txt` (the same `sha256` `5891b5b5…` as in step 5) and a read, `401` with no token, and `godepot verify` said `checked 1 live blobs` and `every live blob has its bytes in the store`. **Seen:** (1) **both replicas restarted once or twice before they were ready** (about 100 seconds): the start check of the store failed with `blobgate: 503 database_unavailable` (the rqlite of blobgate answered a read of level `strong` after the time limit for about a minute, though its cluster had a leader from the start) and once with `connect: operation not permitted` on the Service of blobgate; `serve` stops on such an error and the kubelet starts it again, which is what it is for, but a first install may show restarts; why blobgate's rqlite was slow was not looked into. (2) **`rclone serve s3` 1.68.2 does not do as a store of blobgate**: the registration of the store failed at the delete of its test object (`the block is still on node`), and 1.76.1 passed; that is the S3 node, not godepot. (3) **A value that the chart does not know is accepted without a word**: `--set metrics.port=18101` (the setting is `config.metricsPort`) changed nothing, and the metrics port stayed off until it was given by its name.

**Not run:** the ServiceMonitor (no CRD in that cluster); arm64 in a cluster (all six nodes are amd64); a store other than one S3 node; rqlite without `-fk` (what happens was not tried); a real load beyond the one above (a few hundred requests a second, large files); an upgrade from 0.10.0 with a database that has sealed passwords of the mode `local`, and back.
