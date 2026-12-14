# Production checklist

How-to. What to have done before clients you do not control depend on godepot. Each item names the page that says how, and how you can see that it is done. Tick them in your own copy; nothing here is a setting of the program. What was checked, and what was not, is the last section.

## 1. The database and the store

- [ ] **rqlite has at least two nodes** (three is usual), with foreign keys on (`-fk`), each with a disk that lasts, behind **one address that sends only to a ready node** (`/readyz`). godepot is tested only against clusters ([install-kubernetes.md](install-kubernetes.md), step 1). Check: rqlite's own `/nodes` lists every node (not run here).
- [ ] **godepot's rqlite is its own**: it is not the rqlite of blobgate or of anything else.
- [ ] **blobgate has a tenant for godepot and a store with `dedup: "tenant"`**, and `GODEPOT_BLOBGATE_STORE` names it. Check: `godepot validate` and `godepot check` pass ([configuration.md](configuration.md)).
- [ ] **Two replicas or more** of godepot, so that a restart of one is not an outage ([install-kubernetes.md](install-kubernetes.md#two-replicas)). Check: `godepot_leader` is `1` on exactly one replica, a minute or two after a start ([metrics.md](metrics.md)).

## 2. Secrets

- [ ] **The seal key file** is the same for every replica, comes from a Secret (read-only), and **has a copy kept away from the copy of the database** ([secrets.md](secrets.md)). Without it the passwords sealed in the database cannot be read after a restore.
- [ ] **The tenant's secret of blobgate** is given as `GODEPOT_BLOBGATE_SECRET_FILE`, not in the environment, and has its own copy ([configuration.md](configuration.md#settings)).
- [ ] **The passwords of upstreams and of the directory** are given by the API or as files (`GODEPOT_CRED_*_FILE`), never in a setting that is in git ([secrets.md](secrets.md)).
- [ ] **You know how to change each secret** (`godepot reseal`, a new file and a restart) and **have tried it once** on a copy, not for the first time in an incident.
- [ ] **The first admin's token** is kept in a password manager or deleted; admin tokens are short (`token_max_days` of the server settings, 90 by default, [settings.md](settings.md#server)).

## 3. The network

- [ ] **Tokens and passwords never cross a network in the clear**: HTTPS in godepot ([tls.md](tls.md)) or at the proxy or Ingress in front of it. The chart makes no Ingress; plain HTTP inside the cluster is the default and `serve` logs a warning that says so.
- [ ] **The certificate has an owner and a renewal.** godepot takes changed files with no restart, but nobody renews them for you. Check: `godepot validate` prints `tls: ok (the certificate ends DATE)`; put DATE into an alert.
- [ ] **The metrics port (`GODEPOT_METRICS_PORT`) is off or reachable only from the monitoring**: it has no token ([configuration.md](configuration.md#settings), marked dangerous).
- [ ] **A NetworkPolicy** limits who can reach godepot, rqlite and blobgate (`networkPolicy.allowedFrom` of the chart, **with the namespace of your ingress controller in it**; run 2026-12-14, [install-kubernetes.md](install-kubernetes.md)).
- [ ] **rqlite and blobgate cannot be reached by clients**: only godepot may reach them.

## 4. Accounts and rights

- [ ] **Clients use tokens with an end date and a scope** (repositories, paths, actions), one robot per job; CI jobs use no stored secret ([ci-jobs.md](ci-jobs.md), [access.md](access.md)).
- [ ] **Few accounts have `admin`**; the grants and trusts you made are read once more ([settings.md](settings.md)).
- [ ] **Anonymous reads are on only where you meant them** (a repository's settings, [settings.md](settings.md)).
- [ ] **Proxy repositories** have a cooldown and a block list where you want them, and `immutable_paths` for what must not change ([proxy.md](proxy.md), [policy.md](policy.md)).

## 5. The log and the metrics

- [ ] **The standard error of godepot is shipped** somewhere that outlives a pod. The audit log is one JSON line per write, delete and refusal (message `audit`) and one row in the database; the program never removes the rows ([api.md](api.md#the-audit-log)).
- [ ] **Someone looks at `godepot_refused_total`, `godepot_upstream_changed_total` and `godepot_collect_errors_total`.** `upstream_changed` is an alarm: an upstream gave other bytes for what cannot change ([metrics.md](metrics.md)).
- [ ] **There is an alert for no leader**: `sum(godepot_leader) == 0` for longer than `GODEPOT_LEASE_SECONDS` plus a pass of the collector (the defaults: 120 s and 60 s). Serving does not stop without a leader; the collector and the policies do.
- [ ] **There is an alert for a replica that is not ready** (`/readyz`), and for the disks of rqlite and the space of the store, which godepot does not measure yet ([metrics.md](metrics.md), "Not there yet").

## 6. Backups

- [ ] **The database is copied on a schedule you chose**, and **the last copy was loaded into an empty cluster and checked with `godepot verify`** ([backup.md](backup.md)). A copy never loaded is a hope.
- [ ] **The store is copied or versioned, and the copy is not newer than the oldest copy of the database you keep** (the rule of the two moments in [backup.md](backup.md)).
- [ ] **blobgate's own database has its own backup** (blobgate's page).
- [ ] **The seal key file has a copy** (section 2).
- [ ] **You know how long a restore takes at your size.** It was measured here on 200 KiB only.

## 7. Upgrades and releases

- [ ] **You follow the releases**: only the latest release gets security fixes ([supported-versions.md](supported-versions.md)). Before 1.0 a release may change settings and tables; read the [changelog](../CHANGELOG.md) first.
- [ ] **A copy of the database is taken before every upgrade**; a newer schema is refused by an older program, so a rollback of the image needs the copy ([install-kubernetes.md](install-kubernetes.md#upgrade-and-take-it-away)).
- [ ] **What you install is what was published**: the signature, the provenance and the digest are checked ([verifying-releases.md](verifying-releases.md)), and the image is pinned by digest.
- [ ] **A rolling restart was tried under load** on a copy of your setup, and the clients were not refused.

## 8. Drills

Do each once, on a copy, and write down the date and how long it took.

- [ ] **Delete a pod** of godepot under load: the clients see no error ([install-kubernetes.md](install-kubernetes.md#two-replicas) was run so).
- [ ] **Stop a node of rqlite**, and then the leader: godepot answers, and what was acknowledged is still there ([testing.md](testing.md) does the kill of the leader in Docker).
- [ ] **Take blobgate away for a minute** and bring it back: write down what your clients saw and whether godepot served again with no restart. *Not run here; the page does not say what to expect.*
- [ ] **Restore** the database into an empty cluster and run `godepot verify` ([backup.md](backup.md)).
- [ ] **Lose the seal key** on purpose: `godepot reset-seal-key -yes` and give the passwords again ([secrets.md](secrets.md)).
- [ ] **Run `godepot reconcile`** without `-fix` and read what it says; it changes nothing ([configuration.md](configuration.md#commands)).

## What was checked (2026-12-14) and what was not

This page was written from the pages it links; **the checklist itself was not run as a whole**, on any installation. The commands of the pages (`validate`, `check`, `verify`, `reconcile`, `reset-seal-key`, `curl` for the backup) were run as those pages say. **Not run:** the ServiceMonitor of the chart (the NetworkPolicy was run on 2026-12-14), the alert expressions above (they are written from the metrics page, not tried in a Prometheus), `/nodes` of rqlite as the check in section 1 (the address is rqlite's own, not run against the cluster of the tests), the drill "take blobgate away", and a rolling restart under load with the published chart.
