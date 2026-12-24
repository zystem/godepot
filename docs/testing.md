# Running the tests

How-to. For a contributor. Written 2026-11-17.

The tests that matter need a real rqlite cluster, and some a real blobgate. Without them they skip, and say so. A single rqlite node is refused: a test given one fails with "the tests need a cluster of at least two". One node never forwards a call to a leader and never elects one, and the faults of both (a call that rqlite itself sends twice) cannot happen there.

The stand needs Docker, Go and Python 3 (`tools/test/blobgate-stand.py`, standard library only; it starts no shell).

```bash
BLOBGATE_IMAGE=ghcr.io/zystem/blobgate:0.18.0 tools/test/blobgate-stand.py start
```

```
rqlite: 3 nodes, leader godepot-rqcluster-1240071-1, at http://127.0.0.1:24801
rqlite: 3 nodes, leader godepot-rqcluster-1240072-2, at http://127.0.0.1:24802
export GODEPOT_RQLITE_URL=http://127.0.0.1:24801 GODEPOT_BLOBGATE_URL=http://127.0.0.1:24803 ...
```

(The `export` line is cut; the numbers in the names of the containers are those of the run.)

It starts two rqlite clusters of three nodes each (for godepot on `127.0.0.1:24801`, for blobgate on `:24802`) and a blobgate on `:24803` with two directories for nodes and one store with `dedup: "tenant"`, and prints the `export` lines that the tests read. Each cluster is reached through one address that sends each connection to a ready node in turn (its `/readyz`), as a Service of Kubernetes does, so most calls reach a follower and go through its forwarding to the leader. `tools/rqcluster` does that; it is built and started by the stand, and removes its containers when it is stopped. Take the lines into your shell:

```bash
eval "$(BLOBGATE_IMAGE=ghcr.io/zystem/blobgate:0.18.0 tools/test/blobgate-stand.py start)"
go test -race -count=1 -p 1 ./...
tools/test/blobgate-stand.py stop
```

`TestRqliteLeaderIsKilled` (in `cmd/godepot`) starts a third cluster of its own, writes files from eight clients, kills the leader with `docker kill` after two seconds, waits for the first write acknowledged after that (up to 20 seconds; the call that was on its way to the dead leader is given up after 5 seconds and sent again, and a call as a whole after 15), and goes on for three more. Every write answered `201` must read back with its bytes, and every answer must be `201` or `503`. It takes 16 to 29 seconds (five runs on 2026-12-12 on one workstation).

`-p 1` is **required**: the packages share one database, and each test drops and makes the tables, so two packages at once break each other.

Instead of an image the stand can use the program: `BLOBGATE_BIN=/path/to/blobgate`. Only then can the stand kill and start it again (`blobgate-stand.py kill-blobgate`, `start-blobgate`), and the probes of step 0 (`go run ./tools/probe big|slow|many|kill`, [step0-probes.md](step0-probes.md)) need it.

## The OCI door: the conformance suite and the clients

With the stand running and its variables set, `tools/test/oci-run.py` builds the program, starts it on port 18190 with a repository of the format `oci`, makes an admin account and a token of its own, and runs the **conformance suite** of the OCI distribution specification (fetched and built once into `GODEPOT_OCI_CACHE`, default `$TMPDIR/godepot-oci-cache`, at the commit written in the script), then every client it finds (`crane`, `skopeo`, `helm`, `oras`, `cosign`, `docker`, `podman`). It prints one line for each: `ok`, `skipped` with the reason, or `FAILED`; the exit code is 1 when one that ran failed.

```bash
eval "$(tools/test/blobgate-stand.py start)"
tools/test/oci-run.py
```

```
conformance  ok       SUCCESS! -- 73 Passed | 0 Failed | 0 Pending | 6 Skipped
crane        ok       copy of alpine:3.20 in, the digest of the tag is the same as at the source
skopeo       ok       copy of alpine:3.19 in and out
helm         ok       a chart pushed and pulled, the file is the same
oras         ok       an artifact pushed, a note attached (found by the referrers API), pulled
cosign       ok       an image signed with a key and verified
docker       skipped  the daemon does not take 127.0.0.1:18190 on plain HTTP (add it to insecure-registries): Error response from daemon: ...
podman       skipped  not installed
```

(That is the output of 2026-11-20; the `docker` line is cut. The clients need the network: they copy `alpine` from a public registry.) `tools/ocibig` pushes and pulls a big layer through a running program and reads its memory ([oci.md](oci.md) has the figures): `go run ./tools/ocibig -url http://127.0.0.1:18100 -token $T -name reg/big -pid $(pgrep -f 'godepot serve') -mib 10240`.

## Proxy and group: false upstreams, and the program against real ones

`go test -p 1 ./internal/proxytest` (with the stand's variables) runs the proxy and group repositories of `raw` and `oci` against **false upstreams**, servers of the test that count what they are asked: one that is slow and streams, one that dies in the middle of a body, one that answers `429` with `Retry-After` or `500`, one that gives other bytes under a digest, one that answers `401` for a name, one that asks for a bearer token from a service on another host. The clock of the test is moved to cross a pause or a time to live. Each guard was **taken out on purpose** to see that its test fails (claims, joined fetches, the refusal of private addresses, the held-back last byte, the growing pause, the immutable paths, the negative cache). 100 clients that ask one cold layer make one fetch.

`tools/test/proxy-run.py` runs the program against a real blobgate and rqlite (the stand) and prints one line for each of: a layer of `PROXY_BIG_MIB` MiB (default 5120) through a false registry that sends `PROXY_RATE` MiB a second (default 100); `PROXY_CLIENTS` clients (default 100) that ask a cold layer of `PROXY_COLD_MIB` MiB (default 512); `crane` through a proxy of **Docker Hub**, twice; a group; a raw proxy of `raw.githubusercontent.com`. `PROXY_SKIP_BIG=1` skips the first two. It uses names of repositories of its own for each run, because the stand keeps what an earlier run cached.

```bash
eval "$(tools/test/blobgate-stand.py start)"
tools/test/proxy-run.py
```

```
big      ok       cold pull: first byte after 11ms, the whole layer after 51.287s, digest equal: true; the false registry was asked for the layer 1 time(s); memory of godepot: peak 15708 kB ...
cold     ok       100 clients asked the cold layer: 100 got the whole layer with the right digest, 0 did not (35 answers of 503 with Retry-After were retried); the false registry was asked for the layer 1 time(s); all done after 23.089s; memory of godepot: peak 33180 kB
hub      ok       alpine:3.20 pulled through the proxy of Docker Hub (digest sha256:d9e853e8...); the second pull sent no request upstream (4 requests in all)
group    ok       crane copy to the group went to its write_to (mine); the same image and a public one are read through the group
raw      ok       a file of raw.githubusercontent.com asked twice: one request upstream
```

That is the output of 2026-11-20 (the lines are cut where they end in `...`). Read it as: a **5 GiB** layer sent at 100 MiB a second by the upstream reached the client's first byte after **11 ms** and its last after 51 s, with the digest equal, while godepot held **16 MiB**; asked again it came from the store in 11 s with no word to the upstream. **100 clients** asking one cold 512 MiB layer made **one** fetch; every one got the right bytes; 35 were told `503`, `Retry-After: 5` (the limit of 64 downloads at once, [configuration.md](configuration.md)) and did as a client does, and godepot peaked at 33 MiB. **Not run:** the same through two replicas, a slow or failing node of blobgate, `docker` and `podman`.

## The format go: the real go command

`tools/test/go-run.py` starts the program with a hosted, a proxy (of `proxy.golang.org`) and a group repository of the format `go`, and runs the real `go` command against them: a module zipped and published through the group, built by `go run` from it; `github.com/google/uuid` through the proxy with the real checksum database, and again with an empty module cache; a name under a claimed prefix. It needs the stand and the network.

```
hosted   ok       a module zipped, published to the group (write_to), built by go run from the group: "hello from godepot"
proxy    ok       github.com/google/uuid through the proxy of proxy.golang.org with the real checksum database; again with an empty module cache: no request upstream (6 in all)
group    ok       corp.example.com/internal is not found, and the public proxy was not asked (claimed prefix)
```

(The output of 2026-11-20.) The `go` command refuses to send credentials over plain HTTP, so these repositories are read anonymously.

## The format pypi: twine and pip

`tools/test/pypi-run.py` starts the program with a hosted, a proxy (of pypi.org) and a group repository of the format `pypi`. It installs `twine` into a temporary virtual environment, uploads a wheel through the group, installs it with `pip` from the group, downloads `six` through the proxy twice with no `pip` cache, and asks for a claimed name. It needs the stand and the network.

```
hosted   ok       twine uploaded a wheel to the group (write_to), pip installed it from the group: "hello from godepot"
proxy    ok       six==1.16.0 downloaded through the proxy of pypi.org (files.pythonhosted.org is the file host), the hash checked; again with no pip cache: no request upstream (4 in all)
group    ok       corp-internal is not found, and pypi.org was not asked (claimed prefix)
```

(The output of 2026-11-20, pip 24.0, Python 3.12.3.)

## The format npm: npm itself

`tools/test/npm-run.py` starts the program with a hosted, a proxy (of registry.npmjs.org) and a group repository of the format `npm`, and runs the real `npm` against the group: it publishes a scoped package (and a second version with a tag), installs it, moves a tag, deprecates a version, tries to publish a version again with other bytes, unpublishes a version and then the package; it installs two public packages through the proxy twice (the second time with an empty npm cache) and asks for a claimed name and a claimed scope. It needs the stand, `npm` and `node`, and the network.

```
hosted    ok       npm publish sent @corp/demo 1.0.0 and 1.1.0 (tag next) to the group; npm install took latest (1.0.0) from it: "hello from godepot"
lifecycle ok       dist-tag ls/add, deprecate, a second publish of 1.0.0 with other bytes refused, unpublish of a version and of the package
proxy     ok       left-pad and a scoped package installed through the proxy of registry.npmjs.org, the hashes checked; again with an empty npm cache: no request upstream (6 in all)
group     ok       corp-internal and @corp/ui are not found, and registry.npmjs.org was not asked (claimed)
```

(The output of 2026-11-20, npm 9.2.0, node v18.19.1.)

## The format maven: mvn itself

`tools/test/maven-run.py` starts the program with a hosted, a proxy (of Maven Central) and a group repository of the format `maven`, and runs the real `mvn` with the group as the mirror of everything: it deploys a jar as a release and as a snapshot (twice), deploys the release again, resolves both from the group with an empty local repository; it resolves `commons-io` 2.11.0 (and the plugin that does it) through the proxy twice, the second time with an empty local repository, and asks for a claimed name. It needs the stand, `mvn` and a JDK, and the network; it takes about four minutes.

```
hosted    ok       mvn deploy:deploy-file sent 1.0 and 2.0-SNAPSHOT (twice) to the group; 1.0 again was refused; mvn dependency:get took both back; the metadata names release 1.0 and snapshot build 2
proxy     ok       the plugin and commons-io 2.11.0 came through the proxy of Maven Central, each file checked against its checksum file; again with an empty local repository: no request upstream (1533 in all)
group     ok       com.acme:internal is not found, and Maven Central was not asked (claimed prefix com/acme/)
```

(The output of 2026-11-21, Maven 3.8.7, JDK 21.)

## Cleanup and the trash: the program on its own

Every script is Python (no shell) and shares `tools/test/harness.py`: it builds the program, makes an account and a token, starts the program on a port of its own, and gives it its settings with the API, one call for each thing (`Run.apply`). `tools/test/cleanup-run.py` starts the program with a raw repository whose policy removes everything but `keep/**`, puts four files (one with the same bytes as a kept one), asks for the dry report, turns `enforce` on through the API, and lets the program run the policy by itself. It then looks at the trash, restores one file with the API, empties the rest and waits for the bytes to leave the store. It needs the stand; it takes about two minutes (the policy runs every 60 seconds).

```
dry       ok       the dry report names 3 files of 600000 bytes and says 500000 would be freed (f1's bytes are also kept as keep/dup-of-f1.bin)
enforce   ok       the program ran the policy by itself: 3 files gone, keep/ kept, 3 items in the trash, no byte freed yet
restore   ok       f2.bin came back from the trash, equal to what was written
freed     ok       the trash emptied: 300000 bytes gone from the store (f3); f1 stays held by its kept twin, f2 is back
```

(The output of 2026-11-21.)

## Cooldown and block lists: npm, pip and go

`tools/test/policy-run.py` starts the program with six proxy repositories (a cooldown and a block list for each of npm, pypi and go, in front of registry.npmjs.org, pypi.org and proxy.golang.org). It asks each registry when the two newest versions of `left-pad`, `six` and `github.com/google/uuid` were published, sets the cooldown **between the two ages** so that only the newest is young, and runs the real `npm`, `pip` and `go`: they must take the older version, and the newer one by name must be `403` with the time it will be served; with a block list naming the newest, the same. It needs the stand, `npm`, `python3` with venv, `go` and the network; it takes under a minute.

```
npm       ok       cooldown 77278h: npm install left-pad took 1.2.0 (the latest, 1.3.0, is held back); 1.3.0 by name is 403 "...will be served from..."; with the block list the same
pip       ok       cooldown 32913h: pip took six 1.16.0 (1.17.0 is held back and not in the index); pip install six==1.17.0 fails; with the block list the same
go        ok       cooldown 25291h: go get github.com/google/uuid took v1.5.0, not v1.6.0, the latest (held back; by name 403); with the block list: v1.5.0
```

(The output of 2026-11-21: npm 9.2.0, pip from a Python 3.12 venv, go 1.26.11. The cooldowns are long because the versions are old: the point is that the newest is on one side of the line.)

## Passwords: the program, and the real `npm login`

`tools/test/login-run.py` starts the program with a hosted npm repository and an account with a password set by `godepot set-password` (from the standard input). It checks the password in basic authentication and in `POST /api/v1/login`, runs the real `npm login` **typed at a terminal** (a pseudo-terminal) and publishes with the token it wrote, and locks the account with five wrong passwords. It needs the stand, `npm` and `python3`; it takes seconds.

```
basic     ok       set-password from stdin; login gave a token; the password works in basic authentication for data (404 = allowed, no such package), a wrong one is 401, and the admin API is not opened by it (403)
npm       ok       npm login (typed at a terminal) got a token and wrote it to .npmrc; npm publish with it worked
lock      ok       five wrong passwords: 429 (Retry-After 59 s) for login and basic authentication, also with the right password; the token made before still works
log       ok       the password is nowhere in the log of the program
```

(The output of 2026-11-22, npm 9.2.0. Since 2026-11-26 the script uses ports 19090 and 19092: it had those of `policy-run.py`.)

## CI jobs: the exchange of a signed token

`tools/test/oidc-run.py` starts the program with a robot, a trust, and an issuer that is not our code: `openssl` makes the key and signs the job tokens, the web server of `python3` publishes the discovery document and the keys. Its last line reads the keys of GitHub's real issuer (skipped without a network). It needs the stand and `openssl`; ports 19190 to 19192.

```
exchange  ok       a token signed by openssl gave a godepot token for 900 s; it published releases/app-1.0 (201), not other/x (403), and opens no admin call (403)
refused   ok       a job of another repository 403, an expired token 401, a changed signature 401
log       ok       the audit lines of oidc.exchange are there; neither the job's token nor godepot's is in the log
github    ok       the keys of GitHub's issuer were read (key cc413527-173f-5a05-976e-9c52b1d7b431); a token with that key id signed by us is 401, "the signature is not right"
```

(The output of 2026-11-26.)

**A real job of GitHub Actions** was run once, on 2026-11-26, by a temporary workflow of this repository with the permission `id-token: write`: rqlite, blobgate and godepot inside the runner, the job's own token exchanged. The workflow was removed after, and its commit was taken out of the history of the branch. Its lines:

```
exchange: 201, account ci-real, for 900 s
publish releases/readme: 201 (read back, same bytes); publish other/readme: 403; token for another audience: 401
```

## A directory: LDAP and Active Directory

The tests use a false directory of their own (`internal/testutil/directory.go`). `tools/test/ldap-run.py` runs the program against a **real directory of yours**, given by the variables its head lists; it changes nothing there. With `L_BIND_PW_BY_FILE=1` the program gets the password of the service account in a file (run on 2026-11-28 against AD and AD LDS: all lines `ok`). With `L_CA_BY_API=1` the certificate is not named in the settings but given through the API (one more line, `trust`). A person it logs in must not be the name of a local account in the stand's database (a local account wins): start a fresh stand after `go test`. It needs the stand and `openssl`; ports 19290 and 19292. **The script was rewritten in Python on 2026-12-14 and has not been run against a directory since** (the run of 2026-11-28 above was of the shell version); only its refusal with variables missing was tried.

```
login     ok       alice logged in at the directory: the grant of <group> lets them write (201), that of <other group> does not apply (403), the admin API is closed (403)
password  ok       the directory's password works in basic authentication, also with the name in capitals (200); a wrong one is 401
refresh   ok       after the time of refresh the token still works: the person and the groups were asked again, with no error
refused   ok       not let in: carol=401 dave=401
log       ok       neither password, nor the token, is in the log of the program
```

(The output of 2026-11-27 against Active Directory of Windows Server 2025, the two group names replaced; `carol` is disabled, `dave`'s password has expired. AD LDS passed over LDAPS and StartTLS the same day.)

## What the variables do

| Variable | Meaning |
|---|---|
| `GODEPOT_RQLITE_URL` | The rqlite cluster of the tests, at least two nodes. Without it the tests that need a database skip; with a single node they fail. |
| `GODEPOT_BLOBGATE_URL`, `GODEPOT_BLOBGATE_TENANT`, `GODEPOT_BLOBGATE_SECRET`, `GODEPOT_BLOBGATE_STORE` | A real blobgate for the tests of the blob layer. Without them the layer is tested over a store in memory that links as blobgate does. With them the whole suite runs over blobgate, and each test first removes every key of the tenant. |
| `GODEPOT_TEST_HSMGATE_BIN` | The program of a release of hsmgate (`hsmgate-linux-amd64`). With it `TestHsmgateModesWithTheRealService` runs godepot against `hsmgate dev` (a software token, TLS 1.3, a client certificate): the tenant secret sealed, the passwords moved to hsmgate and back, hsmgate stopped and started. Without it that test **skips and says so**; the same run against a stand-in of the service (`TestHsmgateModes`) needs nothing. CI fetches the release with `tools/test/fetch-hsmgate.py VERSION DIR` (a timeout, a lost connection or a 5xx is tried again, 4 tries 10 s apart; it then checks the keyless signature with `cosign`) and sets this. |
| `GODEPOT_RACE_N` | Rounds of the race tests (default 150). |
| `GODEPOT_BIG_MIB` | Runs `TestBigObject`: a stream of this many MiB through the layer. Skipped without it. |
| `GODEPOT_OCI_CACHE` | Where `tools/test/oci-run.py` keeps the conformance suite it fetched and built (default `$TMPDIR/godepot-oci-cache`). |
| `GODEPOT_STAND_DIR` | Where the stand keeps its directories (default `$TMPDIR/godepot-bg-stand`). |
| `GODEPOT_STAND_NODES` | `1`: the store of the stand has one node, not two (for the probes that write a lot). |
| `GODEPOT_STAND_BLOBGATE_ENV` | More settings for the program of blobgate, separated by spaces (`BLOBGATE_THREADS=64`). |
| `GODEPOT_STAND_PORT` | The first of the three ports of the stand: godepot's rqlite, then blobgate's rqlite, then blobgate (default 24801). The three must be below 32768, out of the kernel's own range of ports. |
| `GODEPOT_STAND_SCRIPT` | The path of the stand script, for `tools/probe kill` (default `tools/test/blobgate-stand.py`). |

## Fuzzing

Go's own fuzzing (`func FuzzXxx(f *testing.F)`). `go test` replays the seeds (`f.Add`) and every input kept in `testdata/fuzz/<target>/` on each run, so a found fault stays a regression test. 17 targets, each a parser of a thing that comes from outside:

| Target | Package | What it checks besides "does not panic" |
|---|---|---|
| `FuzzParseRange` | `internal/format` | an accepted `Range` lies inside the body (`0 <= from <= to < size`) |
| `FuzzParseRule` | `internal/policy` | an entry is a digest or a name, and written out again it reads back the same |
| `FuzzParse`, `FuzzParseSemver` | `internal/gomod` | an accepted address names a module with no `.` or `..` part and a version that is semver |
| `FuzzParse` | `internal/npm` | no `.` or `..` part in the package or the file |
| `FuzzParse`, `FuzzParseFilename`, `FuzzParseHeaders` | `internal/pypi` | no `/` in a project or a file; a project is already normal; header keys are lower case, trimmed |
| `FuzzParse` | `internal/maven` | no `.` or `..` part in group, artifact, version or file |
| `FuzzParse` | `internal/oci` | the image is the front of the path, and the route written again is the path |
| `FuzzSplitToken` | `internal/auth` | a token taken has an id of 12 bytes and a secret of 20 or more, and the parts make the token |
| `FuzzMatch` | `internal/auth` | the scope pattern (it was there before) |
| `FuzzPeek` | `internal/oidc` | a token of a CI job read before anything is checked; an issuer is never empty |
| `FuzzParseParams` | `internal/upstream` | the challenge of an upstream; keys are lower case |
| `FuzzParseCA` | `internal/ldapauth` | only certificates are taken, never a private key |
| `FuzzParse`, `FuzzParseUsers` | `internal/settings` | what is accepted is written out and read again, and the second reading is the same (settings) or accepted (users) |

**The weak form:** `FuzzPeek`, `FuzzParseParams` and `FuzzParseCA` have only a small invariant; they mostly show that a hostile input does not panic or hang. **Not covered:** the bodies a parser reads inside the formats (OCI manifests, `pom.xml`, packuments, `METADATA` beyond its headers, archives of uploads) and what the proxy reads from an upstream's answer.

The run is `python3 -I tools/fuzz.py --seconds 400 --corpus fuzz-corpus --crashes fuzz-crashes --cache fuzz-cache --junit fuzz.xml`, the one entry point of the fuzzing: it finds the targets itself (through `tools/fuzz/run.py`), divides the seconds among them, replays the saved inputs and the seeds of each, then fuzzes it with Go's own cache pointed at `fuzz-corpus/<target>/`, and writes JUnit XML with one case for each target (the properties `seconds_requested`, `seconds_measured`, `execs`, `corpus_files`). `--cache` is optional: a folder that the runner gives, which outlives the run but may be wiped at any time; Go's build cache (`GOCACHE`) and module cache (`GOMODCACHE`) go under it, as absolute paths (a relative one is made absolute; Go refuses a relative `GOMODCACHE`), and the corpus never does. Left out, Go uses its own folders. A failing input goes to `fuzz-crashes/<target>/` with the log, to be committed under `testdata/fuzz/` with the fix. The exit code is 0 only when no target failed and each one measured at least 90 % of its seconds. Go has no merge of a corpus: it keeps the inputs that reach new code, so the corpus is not cut down at the end. The workflow `fuzz` runs it (the run on a pull request is the shared workflow `fuzz-pr-go` of [zystem/ci](https://github.com/zystem/ci), v0.1.2, called by its commit hash; the weekly and manual runs are this repository's own job `long`) for **400 s in all on every pull request** (about 20 s for each of 17 targets), **10200 s once a week** (Sunday 03:37 UTC; **this schedule is to move to Buildbot, where the corpus is kept on a volume, and is removed after the first passing run there**), and for a time that you type when you start it by hand; the results are a build artifact. The tests of the entry point are `python3 -I tools/fuzz/test_entry.py` (run in CI). A failing input is mended in the code, never by a shorter time or by leaving the target out.

**Run 2026-12-16, on one workstation, 20 s for each target** (and 2 s for each through `tools/fuzz/run.py`: 17 targets, none failed). It found one fault, **mended**: npm took `.` and `..` (and `@.` and `@..` as a scope) for names of packages, because the pattern for old names lets a name begin with a dot (`TestDotNamesAreNotPackages`). It also showed two invariants of ours that were wrong, not the code (an empty image in the OCI route, which `CheckImage` refuses later; a `\r` inside a header key), and they were rewritten, not the targets dropped. **Not run:** the weekly run (the workflow has not run on GitHub yet), the first long run.

## What was run

On 2026-11-17, on one workstation with the stand above (blobgate 0.6.1 as the image, two directory nodes, rqlite 10.x as the image `rqlite/rqlite`):

- the whole suite of the blob layer over the store in memory, and over blobgate: all passed;
- `TestBigObject` with 2048 MiB over blobgate: the stream was taken in, linked and made live in 13.6 seconds, read back whole in 3.6 seconds with the digest equal, and a range from the middle was right; the test process held 3 MiB of heap at the end. blobgate's resident memory was 35 MiB when looked at afterwards (not its peak). 10 GiB was **not** run (the disk had 45 GiB free).

Not run: any of this on a second machine, on a cluster of rqlite, or on a slow node.

On 2026-12-09, on one workstation, with both rqlites as clusters of three (`rqlite/rqlite:10.5.1`) and blobgate 0.15.0 as the image: `go test -race -count=1 -p 1 ./...`, 236 tests, none failed but the docs test before this page named `GODEPOT_STAND_PORT`, `TestBigObject` skipped. `TestRqliteLeaderIsKilled` passed 6 times of 6 (1427 to 1785 files acknowledged, none lost; once 5 answers of `503`). With the mark of `meta.Rqlite` taken out on purpose it failed 3 times of 3: once a new file was answered `200` (a guard refused the second try of rqlite's own, after the first was applied), and twice no write was acknowledged after the leader died (not looked into further). **Not run:** the probes of step 0 on the clusters (the old way around docker's port forwarding, `GODEPOT_STAND_HOSTNET`, is gone).
