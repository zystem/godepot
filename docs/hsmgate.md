# Seal the secrets with hsmgate

How-to. Keep the key that seals godepot's secrets in [hsmgate](https://github.com/zystem/hsmgate) (on a token or a card), so that godepot has **no key file** and a copy of the database or of a Secret cannot open them. The settings are in [configuration.md](configuration.md); the key file mode that is the default is in [secrets.md](secrets.md).

**Use it when** a key file in a Secret or on a disk is not acceptable: the passwords of upstreams and of the directory are sealed by a key that never leaves hsmgate, and the secret of the tenant at blobgate can be kept sealed too. **Do not use it when** you have no hsmgate: godepot then needs one more service to be up whenever it starts, and for every password that it opens for the first time (see "When hsmgate does not answer").

## What is sealed

| Secret | In the mode `local` (default) | With hsmgate |
|---|---|---|
| The passwords and tokens of upstreams and of the directory that you give with the API (`upstream/<repository>`, `ldap`) | in the database, sealed with the key file | in the database, **each sealed by hsmgate** (`GODEPOT_SEAL_MODE=hsmgate-rows`); the context of a row is `godepot/seal/v1\|<name>`, so a ciphertext moved to another name does not open |
| The secret of the tenant at blobgate (`GODEPOT_BLOBGATE_SECRET`) | in the environment or a file, in the clear | a ciphertext of hsmgate (`GODEPOT_BLOBGATE_SECRET_SEALED`), context `godepot/blobgate-secret/v1\|<tenant>`; opened once at start. It never goes into the database |

Not sealed by this: the password hashes and the tokens (they are kept as hashes and digests already), and the passwords that a setting names with `password_env` or `token_env` (they come from the environment).

## What hsmgate must have

* **A key** for godepot (here `godepot`) whose policy lets two contexts through: `godepot/seal/v1|` and `godepot/blobgate-secret/v1|`. In the configuration of hsmgate:

```yaml
keys:
  godepot:
    versions: [{token: soft, label: m1}]      # your own token and label
    aad: {mode: context, allow: ["godepot/seal/v1|", "godepot/blobgate-secret/v1|"]}
clients:
  - name: godepot
    identity: {cn: godepot}
    keys:
      godepot: {ops: [encrypt, decrypt]}
```

* **A client certificate** for godepot that the CA of hsmgate signed, and its private key. godepot needs the operations `encrypt` and `decrypt`; `rewrap` is not used.
* **The address** (`https://hsmgate:8443`) and, if its certificate is not signed by a public CA, the CA file.

godepot uses the Go client `github.com/zystem/hsmgate/client` (version 0.1.1 or later: it offers ALPN `http/1.1`, which a service that requires ALPN needs). Over TLS 1.3, with the hybrid key exchange when the service takes it.

## 1. A new installation: set the mode

Give every replica the settings, and no key file:

```bash
export GODEPOT_SEAL_MODE=hsmgate-rows
export GODEPOT_HSMGATE_URL=https://hsmgate:8443 GODEPOT_HSMGATE_KEY=godepot
export GODEPOT_HSMGATE_CERT=/etc/godepot/hsmgate/tls.crt GODEPOT_HSMGATE_KEYFILE=/etc/godepot/hsmgate/tls.key
export GODEPOT_HSMGATE_CA=/etc/godepot/hsmgate/ca.crt        # only for a CA that is not public
godepot validate
```

```
settings: ok
database: ok
settings of the database: ok (2 repositories, 0 rights)
seal: hsmgate-rows (key "godepot"): ok, hsmgate sealed and opened a value
blobgate secret: sealed by hsmgate, and opened
store: ok
```

(2026-12-14, against hsmgate 0.12.4 as `hsmgate dev` makes it, in the test; the `blobgate secret` line is there when the secret is sealed, see step 3, and the `tls` line when a certificate is set.) A database with no secrets takes the mode at its first `serve` or `validate`; **the mode is kept in the database**, with the name of the key, and from then on a replica set to another mode, or to another key of hsmgate, stops and says so.

## 2. A database that has secrets: move them

The replicas may keep running while you try it. Give the command the settings of hsmgate and the key file it is sealed with now (`GODEPOT_SEAL_KEY_FILE`):

```bash
godepot reseal -to hsmgate-rows -dry-run
```

```
dry run: 2 secrets were opened and sealed again and opened once more, and nothing was written; the database is still in the mode local
```

The dry run opens each secret with the key file, seals it with hsmgate and opens it again, so it tries hsmgate and the policy of the key; it writes nothing. Then:

```bash
godepot reseal -to hsmgate-rows
```

```
2 secrets are sealed by hsmgate (key "godepot"): give every replica GODEPOT_SEAL_MODE=hsmgate-rows and the settings of hsmgate, and restart it; the key file may be kept as a copy
```

All the secrets and the mode of the database change **in one transaction**, or none does: a secret that does not come back the same when opened again, or one that was changed meanwhile, stops the move. A replica that is still in the mode `local` cannot write a secret after it (it is told to restart) and stops at its next start:

```
godepot validate: the seal key: not the sealing mode of this database: the database is sealed by hsmgate (hsmgate-rows, key "godepot") and this replica is in the mode local: set GODEPOT_SEAL_MODE=hsmgate-rows with the settings of hsmgate, or move the secrets back with `godepot reseal -to local`
```

Restart every replica with the new settings. The key file may then be taken away; **keep a copy** until you have checked that you can go back.

**Back to the key file:** `godepot reseal -to local` (with `GODEPOT_HSMGATE_*` and `GODEPOT_SEAL_KEY_FILE`; the file is made when it is not there), then take `GODEPOT_SEAL_MODE` out and give every replica the file. It prints the same kind of line.

## 3. The secret of the tenant

Seal it once. The secret is the first line of the standard input, never an argument; the command needs only the settings of hsmgate and the tenant, no database and no blobgate:

```bash
printf '%s\n' "$TENANT_SECRET" | godepot seal-blobgate-secret
```

```
vault:v1:Lp0K…
```

(The ciphertext is longer; cut here.) It is printed **only after hsmgate opened it again and gave the same secret**. Give it as `GODEPOT_BLOBGATE_SECRET_SEALED` (or `_FILE`) **in place of** `GODEPOT_BLOBGATE_SECRET`; giving both is an error. It works with either mode of the passwords. **A new sealed value needs a restart** of the replicas: it is read once at start. Whether blobgate takes a new tenant secret with no stop was not read.

## In Kubernetes

The chart ([install-kubernetes.md](install-kubernetes.md)) takes `sealMode: hsmgate-rows`, `hsmgate.url`, `hsmgate.key`, `hsmgate.existingSecret` (a Secret with `tls.crt` and `tls.key`, and `ca.crt` with `hsmgate.ca: true`) and `hsmgate.secretSealed: true` (the Secret then has `blobgateSecretSealed` in place of `blobgateSecret`; `sealKey` is not needed in the mode `hsmgate-rows`). Run in a cluster on 2026-12-14 with hsmgate's own chart (`oci://ghcr.io/zystem/charts/hsmgate` 0.13.0, a software token, its certificates made by the chart; the key `godepot` with the two contexts in its `config.keys` and a client with `encrypt` and `decrypt`; the client Secret `hsmgate-client-demo` copied to the namespace of godepot): the tenant secret sealed by a Pod with the settings (the command takes the secret from the standard input of an attached Pod), `reseal -to hsmgate-rows -dry-run` and the move on a database with one password, then `helm upgrade --reuse-values --set sealMode=hsmgate-rows --set hsmgate.url=… --set hsmgate.key=godepot --set hsmgate.existingSecret=godepot-hsmgate --set hsmgate.ca=true --set hsmgate.secretSealed=true`: three replicas ready, 30 reads of a proxy repository whose password hsmgate opens all `200`, and the audit of hsmgate named the contexts `godepot/seal/v1|_start-check`, `godepot/seal/v1|upstream/up2` and `godepot/blobgate-secret/v1|godepot`. **hsmgate stopped** (`scale --replicas=0`): the 30 reads still `200` (the password was open), a new password through the API answered `503` with `"code":"seal_unavailable"` after 7 seconds (the client's tries) and **was not written** (the old password still read), and a replica started meanwhile logged `waiting for hsmgate` and stayed not ready while the other two served; **hsmgate started again**: all three ready within 10 seconds, and the same password given again answered `204`.

## When hsmgate does not answer

| When | What happens |
|---|---|
| **At start** | the program waits up to two minutes (it logs `waiting for hsmgate`) and then stops with the error. It tries the key once: a seal and an open. |
| A password that is **already open** (it was opened or given on this replica, and its row has not changed) | goes on working. hsmgate is asked only when the ciphertext in the row is **not the one opened last**; the opened value stays in memory for as long as the row does not change, and no hash of it is kept. |
| A password that **has to be opened and is not** (the first request after a start, a new repository, a password changed by another replica or just now) | the request is answered `503` (the API: `"code":"seal_unavailable"` in the body, tried; a request to a proxy repository: the same code in the body in `raw`, and the word at the start of the message in `oci`; tried in the tests of the proxy repositories with a stand-in of the sealed passwords, **not** against a running hsmgate). hsmgate is **not asked again for 3 seconds**. The old value of a changed password is **not** used in its place. |
| **Giving a password** with the API | needs hsmgate: `503 seal_unavailable` and **nothing is written** |
| A directory login that needs the password of the service account | it is read again at each use; when it cannot be opened the directory is told as not asked, as for any password that cannot be read |
| `/readyz` | does not go red for it: a replica that cannot reach hsmgate still serves what it has open |
| hsmgate answers that the key, the policy or the context is wrong (a `403`) | not "unavailable": the error is shown as it is, and **is not waited for** |

The client tries a call up to four times, with pauses of 1, 2 and 4 seconds, when the service says it can help (locked, busy) or could not be reached.

## The backup

A copy of the database now holds ciphertexts that **only that key of hsmgate opens**. A restore needs the same key in hsmgate (the same token, or a backup of it that hsmgate's own page describes), and the same name of the key in `GODEPOT_HSMGATE_KEY`; otherwise the passwords cannot be opened and are given again (`godepot reset-seal-key -yes` removes them, [secrets.md](secrets.md)). The tenant secret has to be sealed again for a new hsmgate. [backup.md](backup.md) is the rest.

## What was run (2026-12-14) and what was not

**Run:** `TestHsmgateModesWithTheRealService` (`cmd/godepot/hsmgate_test.go`) against the releases **0.12.4** and, later the same day, **0.13.0** (which refuses a client that offers no ALPN protocol; the client 0.1.1 offers `http/1.1`, and the run passed) of hsmgate as `hsmgate dev` runs it (a software token, TLS 1.3, a client certificate, the key `godepot` with the two contexts), and the client 0.1.1, and against a stand-in of the service on a loopback address (`TestHsmgateModes`, the same steps). In both, on a real rqlite cluster and a real blobgate 0.18.0: the tenant secret sealed with the command and opened at start by `validate`; a ciphertext that does not open refused; both secrets given refused; two passwords sealed with the key file moved to hsmgate (a dry run first, then the move; a second move said there was nothing to do); the replica in the old mode refused with the message above; `validate` in the new mode with no key file; a password given with the API; **hsmgate stopped**: the password given then answered `503` with `seal_unavailable`, and the one already open went on; hsmgate started again; the three passwords moved back to the key file and read. Unit tests with a stand-in count the calls: one for twenty reads, one for a changed row, one in 3 seconds when it is down, and refuse a ciphertext under another name. The helm chart renders with the new values.

**Not run:** the `503` of a *request to a proxy repository* whose credential cannot be opened, against a running hsmgate (`TestRawProxyAnswers503WhenTheSealedPasswordCannotBeOpened` and the one for `oci` try it with a stand-in of the sealed passwords: `503`, the code, the upstream not asked, `502` for another error, `200` again; in the cluster only the API's `503` was tried); a card or an HSM behind hsmgate (only software tokens: `dev`, and the chart's); a new version of the key and `rewrap` (godepot does not call it); several replicas that move the rows at once; a secret near the 8 KiB limit of hsmgate; a rotation of the tenant secret at blobgate; the audit of the directory login with a password that cannot be opened.
