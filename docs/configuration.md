# Configuration

Reference. The environment variables and the commands of the program as they are on 2026-11-29. The environment holds only what is needed to start: the repositories, rights, issuers, the directory and the limits of the server are **kept in the database** and set through the API ([settings.md](settings.md)).

## Settings

A secret may be given as `NAME` or as `NAME_FILE` (the path of a file whose contents, without the last line break, are the secret). Setting both is an error. A file is the better way: the value is then not in the environment of the process. This holds for `GODEPOT_BLOBGATE_SECRET` and for every name that `password_env` or `token_env` gives in the settings.

**Changing a secret.** The secret of blobgate is read at start: **restart** the replica. The password of the directory and the credentials of an upstream that are in a file are read again at each use: write the new file (replace it in one step, say with `mv`, so that half a password is never read) and the next request takes it, with no restart. A password that godepot has just checked at the directory is still taken for up to 5 minutes, as before.

| Variable | Default | Meaning |
|---|---|---|
| `GODEPOT_RQLITE_URL` | **required** | The rqlite that holds the records (`http://host:4001`). The program waits for it up to two minutes at start. |
| `GODEPOT_BLOBGATE_URL` | **required** | The blobgate that keeps the bytes (`http://host:18090`). |
| `GODEPOT_BLOBGATE_TENANT` | **required** | The tenant of blobgate that godepot writes as. One instance of godepot is one tenant; two instances share nothing when they have two. |
| `GODEPOT_BLOBGATE_SECRET`, `GODEPOT_BLOBGATE_SECRET_FILE` | **required** (at least 16 characters) | The secret of that tenant (blobgate's `BLOBGATE_TENANTS`). |
| `GODEPOT_SEAL_KEY_FILE` | **required** by `serve` and `validate` | The file of the key that passwords in the database are sealed with. Made when it is not there and the database has no key yet; after that only the same key is taken. On a disk that lasts, the same for every replica, with a copy kept away from the database's backup ([secrets.md](secrets.md)). Read at start. A key that is not right is waited for 30 seconds before the program ends ([secrets.md](secrets.md#time-to-act)). |
| `GODEPOT_BLOBGATE_STORE` | `_default` | The store of blobgate that holds the bytes (`_default` is the one marked default). It must be set to `dedup: "tenant"`: godepot makes the key of a blob from the bytes of an upload by a link, and `validate` and `serve` stop with a message when the store cannot link. |
| `GODEPOT_PORT` | `18100` | The port of everything but `/metrics`: `/healthz`, `/readyz`, the repositories (`/repository/...`, [raw.md](raw.md); `/v2/...`, [oci.md](oci.md)) and the API (`/api/v1/...`, [api.md](api.md)). HTTPS when the two `GODEPOT_TLS_*` settings are given, else plain HTTP: **tokens and passwords are then sent in the clear**, which is for a network that no one else can reach, or behind a proxy that ends TLS ([tls.md](tls.md)). |
| `GODEPOT_TLS_CERT_FILE`, `GODEPOT_TLS_KEY_FILE` | none: plain HTTP | The certificate (PEM, with its chain) and the key that the port is served with over HTTPS ([tls.md](tls.md)). Both or neither. No name in the certificate is checked. Changed files are taken with no restart. |
| `GODEPOT_USERS_FILE` | none | The users file in YAML: accounts with password hashes and rights, and rights of groups ([users-file.md](users-file.md)). Read at start, when it changes and on `SIGHUP`. |
| `GODEPOT_CRED_*`, `GODEPOT_CRED_*_FILE` | none | Passwords and tokens of upstreams and of the directory that a setting names with `password_env` or `token_env` ([secrets.md](secrets.md)). Any name that begins with `GODEPOT_CRED_`. |
| `GODEPOT_METRICS_PORT` | `0` (off) | A port that serves `/metrics` with no token. **Dangerous** when it can be reached from outside the cluster: it shows how much is collected and whether the replica leads. |
| `GODEPOT_GRACE_SECONDS` | `86400` (24 hours; at least 60) | How long a blob that nothing names is kept before the collector removes it. It must be longer than the longest time between a client learning that a blob exists and committing what names it, and longer than a read of a blob lasts: [blob-layer.md](blob-layer.md). |
| `GODEPOT_UPLOAD_TTL_SECONDS` | `86400` (at least 60) | An upload that has not ended after this is swept: its bytes are removed. It must be longer than the slowest upload. |
| `GODEPOT_COLLECT_SECONDS` | `60` (at least 1) | How often the replica that leads makes a pass of the collector. |
| `GODEPOT_COLLECT_BATCH` | `200` (at least 1) | How many things of each kind (graves, uploads, blobs) a pass handles. A full batch makes the replica go on at once, up to 20 passes in a row. |
| `GODEPOT_LEASE_SECONDS` | `120` (at least 10) | How long the replica that leads holds the lease without renewing it. When it dies, another takes over after this time. It must be at least twice `GODEPOT_COLLECT_SECONDS`, and **much longer than the difference between the clocks of the replicas**: the lease is kept by each replica's own clock. A replica whose clock is far ahead and that dies leaves the lease to run out by the real time, which can be long. |

A wrong value is refused at start with every problem named at once.

## Commands

| Command | What it does |
|---|---|
| `godepot serve` | Waits for the database, brings its schema up to date, reads the settings, tries the store, then serves the repositories, the API, `/healthz` and `/readyz` and, while it holds the lease, does the background work. A change of the settings is taken within about two seconds, or at once on `SIGHUP`; stored settings that are not right are refused and the ones in use stay. `SIGTERM` or `SIGINT` lets go of the lease and ends. |
| `godepot validate` | Checks the environment, the certificate, that the database answers, the settings it holds, the seal key and that the store can be used (writes a test object of its own and removes it). Prints `settings: ok`, then `tls: ok (the certificate ends DATE)` when a certificate is set, `database: ok`, `users file: ok (N accounts, M groups)` when there is one, `settings of the database: ok (N repositories, M rights)`, `seal key: ok` and `store: ok`. |
| `godepot migrate` | Brings the schema of the database to the one this program writes, and stops. A database whose schema is newer than the program is refused. |
| `godepot check` | Tries the store: a write of unknown length, a link of the same bytes to a second key, a read of a range, a listing, a delete. |
| `godepot reconcile` | Compares the store with the database. Without `-fix` nothing is changed. With `-fix` the keys that nothing names and that are older than the grace time are removed. Live blobs whose bytes are gone are listed (the first 20) and are **not** repaired: that data is lost and only a restore of the store brings it back. |
| `godepot verify` | For after a restore: checks that every live blob of the database has its bytes in the store, with their size, and changes nothing. Prints `checked N live blobs`, then `every live blob has its bytes in the store` and exits 0; or `MISSING: N live blobs have no bytes in the store` with the first 20 digests and exits 3. Keys in the store that nothing names are told and are not a failure. [backup.md](backup.md). |
| `godepot new-account NAME` | Makes an account (after bringing the schema up to date). `-robot` makes a robot, not a user; `-admin` makes an admin account. The name is 1 to 63 of `a-z 0-9 . _ -`, no `$`. An account has no password: it gets in with tokens. This is how the first admin is made, since the API needs a token. |
| `godepot hash-password` | Prints the hash of the password on the first line of the standard input, for the [users file](users-file.md). Needs no setting and no database. 12 to 128 bytes. |
| `godepot set-password NAME` | Sets the password of a **user** account (a robot has none). The password is the **first line of the standard input**, never an argument (an argument is in the list of processes and in the history of the shell): `printf '%s\n' "$PW" \| godepot set-password alice`. 12 to 128 bytes. Writes the audit log (`password.set`). It prints `the password of alice is set` ([api.md](api.md)). |
| `godepot new-token ACCOUNT` | Makes a token for the account and prints **only the token** on the standard output (the rest, including the end date, goes to the standard error). It is shown once and not kept. `-life` (required, like `720h`, at most the `token_max_days` of the [server](settings.md#server)), `-repositories` and `-actions` (required, comma separated), `-paths` (patterns, none is every path), `-note`. One scope per call; the API makes tokens with more than one. |
| `godepot reseal NEWFILE` | Seals every password of the database with the key of `NEWFILE` (made when it is not there), in one transaction, with the key of `GODEPOT_SEAL_KEY_FILE`. Then every replica needs the new file and a restart. Audit: `seal.reseal` ([secrets.md](secrets.md)). |
| `godepot reset-seal-key -yes` | For a lost key: removes every sealed password and the check value of the key, and prints the names to give again. Everything else stays. Without `-yes` nothing is done. Stop the replicas first. Audit: `seal.reset` ([secrets.md](secrets.md)). |
| `godepot version` | Prints the version. |

`-fix` is for `reconcile` only, `-yes` for `reset-seal-key` only. `-robot` and `-admin` are for `new-account`; `-life`, `-repositories`, `-paths`, `-actions` and `-note` are for `new-token`. Both commands write the audit log (the actor is `cli`).

## Exit codes

| Code | Meaning |
|---|---|
| 0 | done |
| 1 | failed: a wrong setting, the database or the store cannot be used, an error |
| 2 | wrong use: no command, an unknown command or flag |
| 3 | `reconcile` found live blobs whose bytes are not in the store |

## What is served

| Path | Answer |
|---|---|
| `/repository/<repository>/<path>` | the files of a repository: [raw.md](raw.md) |
| `/api/v1/...` | accounts, tokens, the audit log, the settings: [api.md](api.md) |
| `GET /healthz` | `ok` while the process runs |
| `GET /readyz` | `{"checks":{"database":"ok"},"status":"ready"}`, or 503 with `"database":"fail"`, or with `"seal_key":"fail"` while a replica waits for the right seal key |
| `GET /metrics` (on `GODEPOT_METRICS_PORT` only) | [metrics.md](metrics.md) |

The formats served are `raw`, `oci`, `go`, `pypi`, `npm` and `maven` ([settings.md](settings.md)).
