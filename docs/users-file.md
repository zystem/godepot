# The users file

Reference. A file in YAML that people write: accounts with their password hashes and rights, and the rights of groups of the directory, so that nobody edits two places. It is **optional**: without it everything is set through the API and kept in the database ([settings.md](settings.md)). `GODEPOT_USERS_FILE` names it ([configuration.md](configuration.md)).

```yaml
users:
  alice:
    password_hash: "pbkdf2-sha256$600000$..."   # godepot hash-password prints it
    rights:
      - repositories: [files, images]
        actions: [read, write]
  ci-build:
    robot: true                   # no password; gets in with tokens
    rights:
      - repositories: [files]
        paths: [releases/**]
        actions: [read, write]
groups:                           # groups of the directory
  developers:
    rights:
      - repositories: ["*"]
        actions: [read]
```

## Words

| Word | Default | Meaning |
|---|---|---|
| `users` | none | Accounts by name: 1 to 63 of `a-z 0-9 . _ -`, beginning with a letter or a digit. `alice: {}` is an account with no password and no rights. |
| `password_hash` | none: no password, tokens only | What `godepot hash-password` prints (`pbkdf2-sha256$...`, as in the database, at least 600 000 rounds). A **bcrypt** hash (`$2a$`, `$2b$`, `$2y$`) of cost 10 to 16 is taken too; a password of more than 72 bytes never fits one. |
| `robot` | `false` | An account for a program. It has no `password_hash`. |
| `rights` | none | A list of what the account (or group) may do. **Required** for a group. |
| `repositories` | **required** | Patterns of repository names, as in a [grant](settings.md#grants). |
| `paths` | every path | Patterns of paths. |
| `actions` | **required** | `read`, `write`, `delete`, `promote`, `admin`. |
| `groups` | none | Rights by the name of a group of the directory. They do nothing until the directory is set ([ldap.md](ldap.md)). |

A word that is not here, a name given twice, a second document or a file over 1 MiB is an error. **The file makes no admin accounts**: those are made with `godepot new-account -admin`.

## Make a hash

`godepot hash-password` reads the password from the first line of the standard input (never an argument) and prints its hash. It needs no setting and no database. A password is 12 to 128 bytes.

```bash
read -rs -p 'Password: ' PW; echo; printf '%s\n' "$PW" | godepot hash-password; unset PW
```

```
Password: 
pbkdf2-sha256$600000$...
```

(The rest of the hash is cut here; it is different every time.) With the image: `printf '%s\n' "$PW" | docker run --rm -i ghcr.io/zystem/godepot hash-password` (**not run**). Put the line in quotes in the file.

A bcrypt hash made elsewhere (`htpasswd -B -C 12`) can be copied in; without `-C 12` `htpasswd` makes a cost of 5, which is refused.

## What it does

- **What is in the file cannot be changed through the API** (`409`): the rights of a name it has, the password of its account, disabling it.
- **For a name in the file, its rights are those of the file**: rights kept in the database for the same name are not used while it is there.
- Each name of `users` is an account of the database (`"source": "file"`), so that it can have tokens: `godepot new-token ci-build ...` works as for any account. Tokens are made with the command, the API or a login, as always.
- **A name that leaves the file** can do nothing: no password, no rights, and its tokens are refused. The tokens are held back, not removed: they work again if the name returns before they end. Revoke them to be rid of them. To drop everybody give an empty file: taking the setting away leaves the accounts as they were.
- **A name that another account already has** (made by a command, the API or a login at the directory) is refused: the program does not start, `validate` says which.
- The password hashes are **not** copied to the database.

## Changes

The file is looked at every two seconds, and on `SIGHUP`. A changed file is taken whole; one that is not right changes nothing, and the log says `the settings or the users file were not read again; the ones in use stay`. `serve` and the commands that use the database do not start with such a file. Replace the file in one step (`mv`).

**Every replica must have the same file**: each applies its own to the one database.

The audit log has a line `users.apply` with the number of accounts and groups each time a replica takes the file.

## Messages

| Message | What to do |
|---|---|
| `password_hash is not a hash that is taken` | make it with `godepot hash-password` |
| `password_hash has the bcrypt cost N: it is 10 to 16` | make it anew |
| `password_hash: it has "N" rounds: ...`, `it is cut or changed: ...` | copy the whole line of `godepot hash-password` |
| `the users file names an account that exists already ...: [NAME]` | use another name, or leave that account out of the file |
| `the users file is not valid: ...` | the line number is in the rest |
| `the rights of this one are in the users file: change them there` (`409`) | edit the file |

## Checked

- 2026-11-29, the program against a real rqlite and blobgate with hashes made by `htpasswd`: `validate`; a write and a read with a password of the file; the `409`; a hash of cost 5 refused; a file made wrong while it ran changed nothing; a name removed was `401`; the password and the hash were not in the log.
- 2026-11-29, `godepot hash-password` run as above with no setting given; its hash taken by a users file in the tests.
- 2026-11-29, tests: `internal/settings/users_test.go`, `cmd/godepot/users_test.go` (also a login for a token, a token of a robot of the file, and tokens held back and back again).
- **Not run:** rights of a group of the file against a real directory; two replicas; a file mounted from a ConfigMap or Secret of Kubernetes; `docker`, `mvn`, `npm` or `pip` with a password of the file.
