# Back up godepot and restore it

How-to. What to copy, how to copy the database, how to put it back, and how to check the result with `godepot verify`. The reasons are at the end; what was run, and what was not, is the last section.

## What there is to back up

godepot keeps its state in four places. Each has its own copy, and **the copies are of different moments**.

| What | Where it lives | Its copy |
|---|---|---|
| The **database** of godepot: accounts, tokens, repositories, settings, the names of the files, the references, the trash, the audit log, the sealed passwords | its own rqlite cluster (`GODEPOT_RQLITE_URL`) | this page: `GET /db/backup` of rqlite |
| The **seal key file** (`GODEPOT_SEAL_KEY_FILE`) | a file or a Secret | a copy **apart** from the copy of the database ([secrets.md](secrets.md)). With the mode `hsmgate-rows` there is no file: the key is in hsmgate and its backup is hsmgate's own ([hsmgate.md](hsmgate.md#the-backup)) |
| The **bytes** of the files | the store of blobgate (disks, or an S3 bucket) | the means of the store: versions and a lifecycle of the bucket, or a copy of the directories |
| The **database of blobgate** (its stores, tenants, the references of its own) | blobgate's rqlite | blobgate's own `blobgate backup` (its page `docs/backup.md`) |

The settings in the environment and the [users file](users-file.md) are files you already keep in your own configuration management; they are not in any of the four.

godepot and blobgate do **not** share a database: godepot's rqlite is its own, so its copy is taken and put back on its own.

## The rule of the two moments

The database says which blobs exist; the store holds them. After a restore the two come from different moments, and there are two orders:

* **An older database over newer blobs is safe.** The files written after the copy are not in the database; their blobs are in the store and nothing names them. They are strays: `godepot reconcile` counts them and `godepot reconcile -fix` removes them, **once they are older than `GODEPOT_GRACE_SECONDS`** (86400 by default; younger ones may belong to a write in progress, so neither command touches or counts them). What was written after the copy is gone from godepot's point of view, and the clients must push it again.
* **A newer database over older blobs is not safe.** The database names blobs whose bytes the store no longer has (the bucket was restored to an earlier moment, a node was lost). The files are listed, `GET` of such a file answers `500`, and the data is lost. **Restore the store to the moment of the database, or an older database.** `godepot verify` says exactly which.

So: when you copy by hand, take the copy of the database **before** the copy of the store, so that the store is never older than the database; and when you restore, put back a store that is not older than the copy of the database.

## Take a copy of the database

Ask any node of the cluster (in Kubernetes, the Service in front of it) for the file of the database. It is the SQLite file that rqlite gives for itself:

```bash
curl -sS -o godepot.db -w '%{http_code}\n' http://rqlite:4001/db/backup
ls -l godepot.db
```

```
200
-rw-r--r-- 1 user user 188416 godepot.db
```

(2026-12-12, a database with one account and no files, on a stand; the `ls` line is cut to the size and the name. With 20 files of 4 KiB the copy was 204800 bytes in the test.) Check that it is a database before you rely on it: its first 15 bytes are `SQLite format 3`.

The copy holds the whole database: the accounts, the tokens, the settings, the audit log and the passwords of the upstreams and of the directory **sealed** with the seal key. Keep it as you keep a database, with access that is limited, and **never beside the seal key file**.

How often is yours to say: the most you can lose is what was written since the last copy (see the first rule above). rqlite can also copy by itself to an S3 bucket; that is not run here.

## Put it back into an empty cluster

1. **Stop every replica of godepot.** A restore replaces the whole database.
2. Restore the store (the bucket, the directories of blobgate) and blobgate's own database, if they were lost, **first**.
3. Start an empty rqlite cluster of at least two nodes, and load the file through the address in front of it:

```bash
curl -sS -w '%{http_code}\n' -X POST -H 'Content-Type: application/octet-stream' --data-binary @godepot.db http://rqlite:4001/db/load
```

```
{"results":[]}200
```

A cluster that is not empty is **replaced**: the test at the end of this page loaded a second copy over the first and the database was the second one.

4. Put the seal key file back, **the same file** (see below).
5. Check, before the clients see it:

```bash
godepot verify
```

```
checked 0 live blobs
every live blob has its bytes in the store
```

(2026-12-12, the empty database above, on a stand; the exit code is 0.)

6. Start the replicas. `/readyz` answers `200` when the database, the seal key and the store are right.

## The seal key must be the same file

The database keeps a check value of its key. A restored database with **another** key file is refused, and `validate` and `serve` say so:

```
godepot validate: the seal key: not the seal key of this database: the database has secrets sealed with a key and /tmp/…/other.key is not there. Put the key back (from its backup, or from the …
```

(Cut here; the test of 2026-12-12 printed it.) A key that is lost is [secrets.md](secrets.md): `reset-seal-key -yes` removes the sealed passwords, and you give them again. Nothing else in the database depends on the key.

## `godepot verify`

```bash
godepot verify
```

It reads the database and the listing of the store, checks that **every live blob has its key in the store with its size**, and **changes nothing**. It does not read the bytes (that is blobgate's `verify` for its own backups). It exits:

| Exit | Meaning |
|---|---|
| `0` | every live blob has its bytes in the store; keys that nothing names are told and are not a failure |
| `3` | live blobs have no bytes: the first 20 digests are printed; the data is lost until the store is restored |
| `1` | it could not tell (the database or the store did not answer) |

After a restore of an **older** database over newer blobs (printed by the test of 2026-12-12: 20 files in the copy, 10 written after it, one written after the restore, so 21):

```
checked 21 live blobs
every live blob has its bytes in the store
```

The 10 files written after the copy are not mentioned: their blobs are younger than the grace time, and `verify` does not count what may still belong to a write in progress. After the grace time (or with a short `GODEPOT_GRACE_SECONDS`, as the test has it) `verify` adds the line `10 keys in the store that nothing names (not a failure: …)` and `godepot reconcile` says `would remove (dry: nothing was changed, use -fix) 10 keys that nothing names`.

After a restore of a **newer** database over blobs that lost the bytes of 10 files:

```
checked 30 live blobs
MISSING: 10 live blobs have no bytes in the store (data is lost; restore the store). The first:
  03a62ab1aed2b0d2ed1049ca68a254777a40bf11fd5f254b6ad17d3275a76025
  1abf1eb09305a336a76b8a06cc56b9c6da6fca6bca245f89c6c7caecaf330f46
  … (cut here: 10 digests in all)
```

`GET` of such a file answers `500` with `{"error":"the bytes of this file are missing: run `godepot reconcile`"}`; the other files read back with their bytes.

## Before you rely on it

* A copy of the database is taken on a schedule you chose, and the **last one was loaded** into an empty cluster and checked with `godepot verify`. A copy that was never loaded is a hope.
* The **seal key file** has a copy, apart from the copies of the database.
* The **store** has a copy that is **not newer than the oldest copy of the database you keep** (the rule of the two moments), and blobgate's database has its own (blobgate's own `docs/backup.md`).
* You know how long a restore takes: it was measured here on a database of 200 KiB only.

## Why it is made like this

The database is rqlite, which already gives a copy of itself at one moment and takes it back whole, so godepot has no format of its own to keep true. The bytes are blobgate's, and blobgate's stores have their own ways to be copied. What godepot can add is the check of the two together, from the database to the store, and `verify` is that. The strays that an older database leaves are safe by the way the blob layer writes: the bytes first, the row second, and a blob that nothing names waits the grace time ([blob-layer.md](blob-layer.md)).

## What was run (2026-12-12) and what was not

Run, on one workstation, with rqlite 10.5.1 clusters of three nodes (through an address that sends each connection to a node in turn) and blobgate 0.18.0 as the image: `TestBackupAndRestoreOfTheDatabase` (`cmd/godepot/backup_test.go`, 12 seconds, three runs with `-race`): 20 files written, a copy; 10 files, a second copy; the first copy loaded into an empty cluster (the 20 files read back with their bytes, the 10 later ones answer `404`, a new write and the old token work, `verify` exits 0, and `reconcile` with a grace time of one second counts the 10 as strays); the bytes of the 10 files removed from the store and the second copy loaded over the first (`verify` exits 3 and names the 10, `GET` answers `500`, the other files are right); a key file that is not the database's own refused by `validate`. The commands of this page (`curl` for `/db/backup` and `/db/load`, `godepot verify`, `godepot validate`) were also run by hand on the stand.

**Not run:** the copy and the restore on a cluster with files in the gigabytes, and how long they take; a copy taken while writes go on (the test copies between writes, not during them); which node of the cluster served `/db/backup` (the test asked the address in front); a restore while the leader of rqlite changes; rqlite's own copy to S3; a restore of an S3 bucket or of blobgate's database together with godepot's (blobgate's own page says what it ran); Kubernetes; a copy through TLS or with a password on rqlite (a cluster of rqlite with `-auth`).
