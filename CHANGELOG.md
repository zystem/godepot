# Changelog

All notable changes. The form is that of [Keep a Changelog](https://keepachangelog.com), the versions are [Semantic Versions](https://semver.org). Before 1.0 every release is a pre-release and may change settings and tables. The section of a version is the text of its release ([docs/release.md](docs/release.md)).

## [Unreleased]

### Added
* **Fuzz targets** for 16 more parsers of what comes from outside (paths and names of the formats, `Range`, tokens, settings, users, policy rules, headers, certificates), and a workflow `fuzz` (20 s for each on a pull request, 10 min each once a week; `tools/fuzz/run.py`, JUnit XML, the corpus and any crash as an artifact) ([docs/testing.md](docs/testing.md), "Fuzzing").

* **Browse in the web pages** (the next part of O8): `GET /api/v1/browse` lists the repositories a token may read, and `GET /api/v1/browse/<repository>` lists the files of a repository of the format `raw`, `go`, `pypi`, `npm` or `maven` (`?prefix=`, `?after=`, `?limit=`), only what the token may read, with paging. The pages have a Browse page that any account may open; the admin pages still need an admin token. Nothing is stored differently. The format `oci` and groups are not listed yet ([docs/api.md](docs/api.md), [docs/web.md](docs/web.md)).

* **golangci-lint** in CI (job `analysis`), with the linters `govet`, `staticcheck`, `ineffassign`, `errcheck`, `gocyclo` (limit 15), `misspell`, `unused` and `gofmt`, in place of the Go Report Card that was shut down. About 140 findings were mended (unchecked errors of `Close` and of writes to a terminal, a few simplifications). 109 functions are over the limit of `gocyclo`; they are the baseline and are listed in [docs/gocyclo-debt.md](docs/gocyclo-debt.md).
* **Supply-chain checks**: the workflow `govulncheck` (on every pull request, every push to `main` and every day), the workflow `scorecard` (OpenSSF Scorecard, weekly and on a push to `main`; the result goes to code scanning), and in the release workflow `tools/release/verify.py` (the provenance of the image, the chart and the archives is verified before the release is made) and a release asset `godepot_X.Y.Z.intoto.jsonl` ([docs/verifying-releases.md](docs/verifying-releases.md): SLSA Build L2, not L3).

### Fixed
* **npm took `.` and `..` for the names of packages** (and `@.` and `@..` for scopes). They are refused now (found by the fuzz target).

## [0.11.1] - 2026-12-14

A fix in the chart (the Pods ignore the service links of Kubernetes), and the test stand and the scripts of the real clients in Python. The program is the same as 0.11.0 but for its tests.

**To upgrade from 0.11.0:** nothing is stored differently (the schema stays at 10); replace the image (and the chart: its Pods have one setting more, `enableServiceLinks: false`, so they restart). Nothing to set.

### Changed
* **The Pods of the chart have `enableServiceLinks: false`.** Kubernetes puts the Service `godepot` into the environment of the Pods of the namespace as `GODEPOT_PORT=tcp://…`, which is the name of godepot's own setting of the port: a Pod of your own that runs `godepot` there stopped with "the settings are not right" (seen in a cluster on 2026-12-14). The Pods of the chart set the port themselves, so they were not hit; a test (`TestThePodsOfTheChartIgnoreServiceLinks`) keeps the line in the template.

### Tests
* **The scripts that run the real clients are Python** (`tools/test/*-run.py`, with `tools/test/harness.py` for what they share; they were `*-run.sh` and `apply.sh`): no shell, processes started with a list of arguments, HTTP, files, zip, base64 and the terminal for `npm login` are Python's own, and only the real clients, `go build` and `openssl` are run as programs. Run on 2026-12-14 against the stand with the same results as the lines they print state: `cleanup`, `go`, `pypi`, `npm`, `maven`, `proxy` (with `PROXY_BIG_MIB=64 PROXY_COLD_MIB=32 PROXY_CLIENTS=5`), `oci` (conformance 73 passed, 0 failed), `policy`, `login`, `oidc`. **Not run:** `ldap-run.py` against a directory (it needs a real one; only its refusal with the variables missing was tried), and `proxy-run.py` with the default sizes (5120 MiB, 100 clients).
* **The test stand is a Python script**, `tools/test/blobgate-stand.py` (it was `blobgate-stand.sh`): the same four commands (`start`, `stop`, `kill-blobgate`, `start-blobgate`) and settings, with no shell: processes are started with a list of arguments, HTTP and files are the language's own. `start` also adds the variables the tests read to `GITHUB_ENV`, so CI starts it in a step of its own. The full suite ran on it with the same result (22 packages, 84.3%).
* A request to a proxy repository (`raw` and `oci`) whose sealed password cannot be opened because hsmgate cannot be reached is tried: `503` with the code `seal_unavailable`, the upstream not asked, `502` for any other error, served again when hsmgate answers.

## [0.11.0] - 2026-12-14

Secrets can be sealed by hsmgate, with no key file.

**To upgrade from 0.10.0:** nothing is stored differently (the schema stays at 10); replace the image (and the chart, which has new optional values). Nothing changes until you set `GODEPOT_SEAL_MODE`. **After you move the passwords to hsmgate** (`godepot reseal -to hsmgate-rows`) a replica of 0.10.0 or older cannot read them and stops: to go back to such a version, move them back first (`godepot reseal -to local`) ([docs/hsmgate.md](docs/hsmgate.md)). Take a copy of the database first ([docs/backup.md](docs/backup.md)).

### Added
* **Secrets sealed by hsmgate** ([docs/hsmgate.md](docs/hsmgate.md)). `GODEPOT_SEAL_MODE=hsmgate-rows` (with `GODEPOT_HSMGATE_URL`, `_KEY`, `_CERT`, `_KEYFILE`, `_CA`) seals each password of an upstream and of the directory in hsmgate, so godepot has **no key file**; the mode and the name of the key are kept in the database and a replica set to another one stops and says how to move. `godepot reseal -to hsmgate-rows|local [-dry-run]` moves every password in one transaction (each is opened again before it is written). hsmgate is asked only when the ciphertext of a row is not the one opened last; with hsmgate down what is open goes on, and what has to be opened is answered `503` with the code `seal_unavailable` (not asked again for 3 seconds; a start waits up to two minutes). `GODEPOT_BLOBGATE_SECRET_SEALED` and `godepot seal-blobgate-secret` keep the secret of the tenant sealed too. The default stays the mode `local` with the key file. Uses `github.com/zystem/hsmgate/client` v0.1.1. The chart takes `sealMode`, `hsmgate.*` and `hsmgate.secretSealed`. Run against hsmgate 0.12.4 and 0.13.0 as `hsmgate dev` runs it (`TestHsmgateModesWithTheRealService`, also in CI: `tools/test/fetch-hsmgate.py`); not run on a card or in a cluster.

## [0.10.0] - 2026-12-14

A Helm chart, a backup page with `godepot verify`, a shorter wait for a hung call to rqlite, and a production checklist.

**To upgrade from 0.9.1:** nothing is stored differently (the schema stays at 10); replace the image. Take a copy of the database first, as [docs/backup.md](docs/backup.md) says. The chart is new: [docs/install-kubernetes.md](docs/install-kubernetes.md).

### Added
* **A Helm chart**, `charts/godepot`: two replicas with no volume, the tenant's secret and the seal key from a Secret (read-only, the same file for every replica), a Service, a PodDisruptionBudget, and a ServiceMonitor, a NetworkPolicy, HTTPS and a users file when asked for. The release workflow will publish it as `oci://ghcr.io/zystem/charts/godepot` with the same signature and attestation as the image (the steps of `release.yml`; this is the first release that has it, so the package in `ghcr.io` is private until its owner makes it public). `helm lint` and `helm template` run in CI, and `TestEverySettingIsInTheChart` fails when a setting of the program has no place in the chart.
* **[docs/install-kubernetes.md](docs/install-kubernetes.md)**: install in a cluster, step by step (a cluster of rqlite with `-fk`, [docs/examples/rqlite-cluster.yaml](docs/examples/rqlite-cluster.yaml), blobgate and its store, the secrets, the chart, the first account), run on 2026-12-13 in a real cluster, and what was not run.
* **`godepot verify`**: after a restore, checks that every live blob of the database has its key in the store with its size, and changes nothing. Exit 0, or 3 with the first 20 missing digests ([docs/backup.md](docs/backup.md)). `reconcile` did the same check with the removal of strays added; `verify` is the name of spec O6 and cannot remove anything (`-fix` is refused).
* **[docs/production-checklist.md](docs/production-checklist.md)**: what to have done before clients depend on godepot (rqlite and the store, secrets, network, rights, log and alerts, backups, upgrades, drills), each item with the page that says how. Written from the other pages; the checklist itself was not run as a whole.
* **[docs/backup.md](docs/backup.md)**: how to copy the database with rqlite's own `/db/backup`, put it into an empty cluster with `/db/load`, what the seal key file must be, and the two orders of the moments (an older database over newer blobs is safe; a newer database over older blobs loses data and `verify` names it). Run by a new test, `TestBackupAndRestoreOfTheDatabase`.

### Changed
* **A call to rqlite that gets no answer is given up after 5 seconds and sent again**, instead of being waited for up to 12 to 15 seconds. When the leader of rqlite was killed, a call that had gone to it could wait for the whole timeout of rqlite before the client saw `503`; now it is sent again to the new leader after one try. A list is still applied once at most (the mark of each list refuses a second try); a try that was given up may be applied by the old leader a little later, and then the new try is the one that is refused, and the caller gets the answer of the one that was applied. A call is still given up after 15 seconds in all, and the time of the retries after a quick failure is still 3 seconds.

* Tested against blobgate 0.18.0: CI, the test stand and the README use its image, and the client library `github.com/zystem/blobgate` is 0.18.0. Nothing in godepot changes. 0.18.0 adds the sealing of the stores' secrets by hsmgate on the blobgate side, off by default. `golang.org/x/net` is no longer needed by the module and leaves `go.mod`.

## [0.9.1] - 2026-12-12

A rebuild with a fixed Go, and the first web pages for an admin.

**To upgrade from 0.9.0:** nothing is stored differently (the schema stays at 10); replace the image. Update soon: Go 1.26.11 of 0.9.0 has five known vulnerabilities in `net/http` and `mime/multipart` that the program calls (see Security).

### Security
* Built with Go 1.26.12 (the Dockerfile, `go.mod`), which fixes GO-2026-7037, 7039, 7049, 7051 and 7052 in `net/http` and `mime/multipart` of the standard library: govulncheck found them in code that godepot calls (`internal/upstream`, `internal/metrics`, `internal/pypi/upload.go`), and CI was red on them. `golang.org/x/net` is 0.64.0 and `golang.org/x/crypto` 0.60.0.

### Changed
* Tested against blobgate 0.17.1: CI, the test stand and the README use its image, and the client library `github.com/zystem/blobgate` is 0.17.1. Nothing in godepot changes. 0.17.1 is a rebuild with the same fixes of Go, and fixes a start that could fail with `duplicate column name` on a cluster of rqlite; update blobgate from 0.17.0 and older.

### Added
* **Web pages for an admin** at `/ui/` (a first part of O8): accounts, tokens, repositories, the audit log and the trash, on the existing API. One HTML file, one script and one style sheet in the program; the token is kept in the page's memory and sent in the `Authorization` header (no cookie, so nothing to forge), under a policy with no inline script or style. A password does not give the admin pages: they need an admin token. Browsing, search and the setup lines of clients are not there yet ([docs/web.md](docs/web.md)).

## [0.9.0] - 2026-12-09

A fix for a write answered wrongly when rqlite has more than one node, and tests that run only against rqlite clusters.

**To upgrade from 0.8.0:** nothing is stored differently: the schema stays at 10, and the program makes one more table, `exec_marks`, by itself at its first write (the account of godepot in rqlite must be allowed to create a table). Going back to 0.8.0 should be possible, since it does not look at a table it does not know (not run), but 0.8.0 has the fault below. Update soon if rqlite has more than one node. The tested blobgate is 0.17.0, which fixes a loss of data of its own with a cluster of rqlite.

### Fixed
* **A write could be answered wrongly when rqlite has more than one node.** A node of rqlite that sends a call on to the leader tries it twice by itself, so a list of statements could be applied by the first try and refused by its own guard at the second: a new file was then answered `200` instead of `201` (seen in a test that kills the leader); in the same way a token revoked could be answered as not found, and a lease taken as not taken (read in the code, not seen). Every list now carries a mark (a row of the new table `exec_marks`, kept an hour) and is applied once at most; its answer is that of the try that counted. A call that fails is sent again for up to 3 seconds (a change of leader), which the mark makes safe for a write.

### Changed
* The tests run against rqlite clusters of three nodes, never a single node, reached through an address that sends each connection to a ready node in turn (`tools/rqcluster`); a test of a database with one node fails. A new test kills the leader while files are written and finds every acknowledged file. The stand's ports can be moved with `GODEPOT_STAND_PORT`; `GODEPOT_STAND_HOSTNET` is gone ([docs/testing.md](docs/testing.md)).
* Tested against blobgate 0.17.0: CI, the test stand and the README use its image, and the client library `github.com/zystem/blobgate` is 0.17.0 (both were 0.15.0). Nothing in godepot changes. What blobgate 0.17.0 changes for a store of godepot: it fixes a loss of data with an rqlite cluster of its own (a one-call write that the cluster applied twice was answered 404 and its blocks were removed; now 503 and the blocks stay), so update it when its rqlite has more than one node; its database calls time out after 8 seconds (were 15) and are sent again for up to 3 seconds. What 0.16.0 changed: an S3 bucket with versioning `Enabled` is refused when the store is registered; a slow node is left behind when `min_acks` is less than the number of nodes (see blobgate's `CHANGELOG.md` and `docs/upgrading.md`).

## [0.8.0] - 2026-12-08

The settings move into the database, and are set through the API; passwords kept there are sealed with a key of the server's own; HTTPS on the port; accounts and rights may come from a YAML file written by hand.

**To upgrade from 0.7.1:** back up rqlite and stop every replica of 0.7.1; make a place on a disk that lasts for the seal key and set `GODEPOT_SEAL_KEY_FILE` (the first `serve` makes the key there: keep a copy); start 0.8.0, which brings the schema from 8 to 10 (there is no way back); then give the repositories, rights, issuers, trusts and the directory again through the API ([docs/settings.md](docs/settings.md)), as nothing is read from the old settings file.

### Changed
* **The settings file is gone.** Repositories, rights, issuers, trusts, the directory and the limits of the server are kept in the database and set through the API ([docs/settings.md](docs/settings.md)). `GODEPOT_CONFIG_FILE`, `GODEPOT_TOKEN_MAX_DAYS`, `GODEPOT_MAX_DOWNLOADS`, `GODEPOT_MIN_DOWNLOAD_RATE`, `GODEPOT_TRASH_DAYS` and `GODEPOT_CLEANUP_SECONDS` are no longer read. There is no import of an old file. The schema is 10.
* `password_env` and `token_env` take only names that begin with `GODEPOT_CRED_`; `ca_file` of the directory is not taken (give the certificates with the API).
* `GET /api/v1/repositories` answers a list of repositories; `GET /api/v1/settings` answers everything.
* Tested against blobgate 0.15.0: CI, the test stand and the README use its image (they used 0.6.1); the client library `github.com/zystem/blobgate` is 0.15.0.
* gosec runs in CI with all its rules: unchecked errors (G104) are no longer left out ([docs/security-policies.md](docs/security-policies.md)).
* **`serve` and `validate` need `GODEPOT_SEAL_KEY_FILE`**: the file of the key that passwords in the database are sealed with, made at the first start. Keep it on a disk that lasts and keep a copy ([docs/secrets.md](docs/secrets.md)).
### Added
* A users file in YAML (`GODEPOT_USERS_FILE`): accounts with password hashes (made by the new command `godepot hash-password`; bcrypt is taken too) and rights, and rights of groups, read again when it changes; what is in it cannot be changed through the API ([docs/users-file.md](docs/users-file.md)). A new dependency, `go.yaml.in/yaml/v3`.
* The plan: web pages that set the server up, later a Terraform provider; not built yet ([docs/plan.md](docs/plan.md)).
* HTTPS on the port of godepot, when `GODEPOT_TLS_CERT_FILE` and `GODEPOT_TLS_KEY_FILE` are given; changed files are taken with no restart. Without them the port is plain HTTP as before, and `serve` logs a warning ([docs/tls.md](docs/tls.md)).
* The passwords of upstreams and of the directory can be given with the API (`PUT /api/v1/credentials/...`) and are kept sealed in the database; `godepot reseal` moves them to another key, `godepot reset-seal-key` gets back to work when the key is lost ([docs/secrets.md](docs/secrets.md)).
* The passwords and tokens that `password_env` and `token_env` name (upstreams, the directory) may be in a file, `NAME_FILE`; a new one in the file is used with no restart ([docs/configuration.md](docs/configuration.md)).
* The project's documents: [CONTRIBUTING.md](CONTRIBUTING.md), [SECURITY.md](SECURITY.md), [GOVERNANCE.md](GOVERNANCE.md), the security requirements, threat model, assurance case and policies; dependency review and a sign-off check on pull requests.

### Fixed
* The release script builds both programs before it writes an archive: the arm64 program of 0.7.1 is stamped as built from a changed tree (the source was that of the tag), so it cannot be made again byte for byte ([docs/verifying-releases.md](docs/verifying-releases.md)).

## [0.7.1] - 2026-11-28

The first release with files. The program is that of 0.7.0.

### Added
* An image (`ghcr.io/zystem/godepot`), binaries for linux/amd64 and linux/arm64, checksums, a bill of materials, signatures and build provenance, made by the release workflow ([docs/verifying-releases.md](docs/verifying-releases.md)).

## [0.7.0] - 2026-11-28

Parts of steps 7 and 8 of [docs/plan.md](docs/plan.md). No image and no signed files.

### Security
* `POST /api/v1/login` took the action `admin`, so an admin account's password could reach the admin API. It was in `main` only: no release had it.

### Added
* Cleanup policies, which report first and remove only when told to, and a trash from which what was removed can be restored ([docs/cleanup.md](docs/cleanup.md)).
* Cooldown and block lists of a proxy ([docs/policy.md](docs/policy.md)).
* Passwords of local accounts, `POST /api/v1/login`, basic authentication and `npm login` ([docs/api.md](docs/api.md)).
* Tokens for CI jobs by OIDC ([docs/ci-jobs.md](docs/ci-jobs.md)).
* Logins with LDAP and Active Directory, grants by group ([docs/ldap.md](docs/ldap.md)).

### Changed
* **The database moves from schema 5 to 8, with no way back.** Back up rqlite, and stop all replicas of the old version first.

## [0.6.0] - 2026-11-21

Steps 4 to 6 of the plan: the format `oci`, proxy and group repositories, and the formats `go`, `pypi`, `npm` and `maven`. The notes are with the release on GitHub.
