# Functions over the limit of gocyclo

Reference. The linter `gocyclo` of [golangci-lint](https://golangci-lint.run/) is on with the limit **15** (`.golangci.yml`). When it was switched on (2026-12-17, golangci-lint v2.16.0) **109 functions were over the limit: 69 in the program and 40 in tests.** They are the baseline: the file sets `new-from-rev` to the commit before the change, so a function on this list is checked again as soon as its lines change, and every new function is checked at once. The baseline is not a way to raise the limit: each refactoring takes functions off this list, and when it is empty the setting `new-from-rev` is removed. **Refactored so far (2026-12-17): 55 functions, taken off the list, 54 are left:** the `parse` of npm, pypi, maven and oci, `loadConfig`, the `key` of a JWK, `mayReadSomewhere`, the `check` of an OCI manifest, `wheelMetadata`, `read` of the settings calls, `challenge` of the upstream client (a token service), and the tests `TestNames` and `TestUsersFile` (split in two, the same checks), `Plan` of the cleanup engine (compared with the old code on a real rqlite cluster: 6000 reports on random repositories, then the changed lines of the old code, one by one), `(*Trash).Move` and `(*Layer).Reconcile` (compared with the old code on a database and a store that are made up in the test, 20000 and 3000 cases, with a failure at each step; the calls they make are the same, in the same order), `(*Raw).get` and `(*Raw).list` (compared with the old code on a database and a store made up in the test, 20000 requests each, with the headers, the metrics, the read log and the queries compared too), `(*Layer).Ingest`, `(*Raw).put` and `(*Raw).commit` (the same way: 30000 uploads with a failure at each step, and 20000 writes; the statements, the calls to the store, the answers and the metrics are the same), `(*Raw).fetch` and `(*OCI).putManifest` (the same way, with a real HTTP server as the upstream for the first: 3000 fetches, and 20000 manifests; the calls, the answers, the headers and the metrics are the same), `(*NPM).add` and `(*PyPI).upload` (the same way: 20000 publishes and 20000 uploads of random forms, tarballs and wheels, with a failure at each step; the calls, the answers and the metrics are the same), `(*NPM).change` and the `inspect` of a tarball (the same way: 20000 changes of random packuments, with the order of a map hidden, and 20000 random tarballs with the limits of the number of entries and of the size; the answers, the calls and the errors are the same), `(*Raw).has` and `(*Raw).proxyGet` (the same way: 4000 questions and 6000 requests against random databases, with a waiting reader at each end of a fetch, a failed database, a block list and a credential that cannot be opened; the queries, the calls to the upstream and the answers are the same), `(*Maven).generate` (30000 random lists of files, for the versions and for a snapshot, with a failing database; the bytes and the time are the same) and `(*PyPI).proxyIndex` (40000 random indexes with the cooldown, the lists, yanked and metadata fields, a stale copy and each way the index is missing; the status, the headers and the body are the same; the part that asks the upstream, `cached`, was not changed and is not in the comparison) and `(*Client).doTarget` (6000 random requests against a real HTTP server: every status, a token service that answers well, badly or not at all, credentials and tokens, a pause that is on, a full slot, a slow rate, a caller that goes away; the answers, the errors, the pause written down, the counters and the slots are the same), `(*NPM).proxyDoc` and `(*NPM).source` (20000 random packuments with cooldowns, block lists, held-back `latest` tags and stale copies, and the answers for a packument that is missing; the status, the headers and the body are the same; the old code died on a manifest that has no `dist`, and the new one gives it one; the part that asks the upstream, `cached`, was not changed and is not in the comparison), `(*Server).credentials` (400 random calls against a real rqlite cluster and a real seal store: every method, name, body and principal; the status, the headers, the body, the calls to `CredentialChanged`, the audit rows and the kept secret are the same; a failure of the store was tested by the parts alone, not by the comparison), `(*Rqlite).exec` (400 random lists against a made-up rqlite that answers as the test says: a list that ran, each kind of refusal, a mark that is there or not, a table of the marks that was removed, wrong numbers of results, a database that does not answer; the statements sent, the results, the errors and the state of the client are the same; no real cluster was in the comparison, the tests of the parts run against the made-up one and `twice_test.go` against a real one), `(*NPM).hosted` (the choice of what to do for a kind of address and a method was compared with the old `switch` on every kind, every method and with and without a tag: 234 combinations, all the same), `(*Server).exchange`, `(*Server).tokens` and `(*Server).directoryCA` (the same way, against a real rqlite cluster: 3000 random calls of each, with the old and the new handler side by side on the same state; every method, body, caller, scope and query, expired and broken certificates, a database that is down, an issuer that is down, a flood of wrong tokens from one address; the status, the headers, the body, the rows of the tokens and of the trusted certificates, the audit lines and the counters of refusals are the same; the comparison found one change on its first run, the name of the body's type in the message about a body that does not fit, and it was put back), `(*PyPI).hosted`, `(*PyPI).source` and `(*Server).principal` (the choice of what a hosted PyPI repository does for a kind of address and a method was compared with the old `switch` on every kind and every method, with the answer, the headers and the right that is asked for; the choice of a file in an index, with its metadata, its hash and an address on the upstream itself, was compared on 200000 random indexes, names and answers of the cache; `principal` was compared against a real rqlite cluster, 4000 random requests for each of two settings, with a directory and without: no header, tokens that are good, expired or broken, passwords good and wrong, a token as the password, headers that are not understood, a locked account, a flood from one address, a directory that is down and a database that is down; the principal, the status, the headers, the body, the audit rows, the state of the locks and the counters of refusals are the same; the part of `source` that asks the upstream, `cached`, was not changed and is not in the comparison, and a test through a real proxy covers the answer when its index is not JSON), `(*OCI).proxyManifest`, `(*OCI).pullManifest` and `(*OCI).storeFetched` (the same way, with a real HTTP server as the upstream and a database and a store made up in the test: 4000 random requests for a manifest, by its digest or its tag, with the cache holding it or not, a tag that is fresh or stale, a name that the upstream lacked lately, a pause, a database that fails at each query and at each step of the write, every answer of the upstream to a HEAD and to a GET, manifests that are images, indexes, artifacts, too large for a row, not JSON, not valid or cut short, a request that waits for another and one that goes away; the status, the headers, the body, every query and write of the database, the calls to the store, the requests that reached the upstream and the counters are the same; the one difference the comparison found was the clock: the `Retry-After` of a pause is counted from the real time, so it may differ by a second), `Check`, `checkProxy`, `checkTrust`, `checkLDAP`, `checkGroup` and the users file's `check` of the settings, `ParseRange`, `validName` and `checkZip`. Each was compared with the old code on millions of inputs by a differential fuzz run (the old and the new function side by side, the same answer, a changed message is found), and the tests of the package pass. The list is taken from the run of that day, with the fixes of the other linters in; it is not generated again.

## In the program

| Complexity | Function | File |
|---|---|---|
| 68 | `run` | `cmd/godepot/main.go` |
| 52 | `(*Server).api` | `internal/server/api.go` |
| 31 | `(*Server).configure` | `internal/server/config.go` |
| 25 | `main` | `tools/proxybig/main.go` |
| 24 | `(*app).resealTo` | `cmd/godepot/hsmgate.go` |
| 23 | `(*Directory).serve` | `internal/testutil/directory.go` |
| 23 | `main` | `tools/ocibig/main.go` |
| 22 | `probeSlow` | `tools/probe/main.go` |
| 20 | `(*app).validate` | `cmd/godepot/main.go` |
| 20 | `probeMany` | `tools/probe/main.go` |
| 19 | `probeKill` | `tools/probe/main.go` |
| 18 | `(*OCI).finish` | `internal/oci/blobs.go` |
| 17 | `(*app).pass` | `cmd/godepot/main.go` |
| 17 | `(*NPM).Serve` | `internal/npm/npm.go` |
| 17 | `(*Server).check` | `internal/server/ldap.go` |
| 16 | `probeBig` | `tools/probe/main.go` |

## In tests

| Complexity | Function | File |
|---|---|---|
| 61 | `hsmgateModes` | `cmd/godepot/hsmgate_test.go` |
| 55 | `TestBackupAndRestoreOfTheDatabase` | `cmd/godepot/backup_test.go` |
| 51 | `TestTheKeyOfADatabase` | `internal/seal/seal_test.go` |
| 45 | `TestRawThroughTheProgram` | `cmd/godepot/raw_test.go` |
| 38 | `TestRawEndToEnd` | `internal/server/server_test.go` |
| 35 | `TestCommandsAgainstTheStand` | `cmd/godepot/run_test.go` |
| 34 | `TestOCIThroughTheProgram` | `cmd/godepot/oci_test.go` |
| 34 | `TestLoginAndLock` | `internal/auth/password_test.go` |
| 31 | `TestPasswords` | `internal/server/login_test.go` |
| 30 | `TestRqliteLeaderIsKilled` | `cmd/godepot/raft_test.go` |
| 27 | `TestNPMHosted` | `internal/proxytest/npm_test.go` |
| 26 | `TestUsersFileThroughTheProgram` | `cmd/godepot/users_test.go` |
| 26 | `TestRaces` | `internal/oci/oci_test.go` |
| 26 | `TestHsmgateRowsAreOpenedOnlyWhenTheCiphertextChanges` | `internal/seal/hsmgate_test.go` |
| 25 | `TestCleanupReportEqualsEnforcement` | `internal/proxytest/cleanup_test.go` |
| 25 | `TestBrowseShowsWhatTheTokenMayRead` | `internal/server/browse_test.go` |
| 24 | `TestMovingTheSecretsBetweenTheModes` | `internal/seal/hsmgate_test.go` |
| 22 | `TestServe` | `cmd/godepot/run_test.go` |
| 22 | `TestTheStoreOfTheLayer` | `internal/blobgate/store_test.go` |
| 21 | `(*registry).handler` | `internal/proxytest/oci_test.go` |
| 21 | `TestCredentialsFromTheDatabase` | `internal/upstream/credentials_test.go` |
| 20 | `TestTokenLife` | `internal/auth/auth_test.go` |
| 20 | `TestReconcile` | `internal/blob/blob_test.go` |
| 20 | `TestPyPIHosted` | `internal/proxytest/pypi_test.go` |
| 20 | `TestSettingsByAPI` | `internal/server/config_test.go` |
| 20 | `TestACIJobExchangesItsToken` | `internal/server/oidc_test.go` |
| 19 | `TestRevokeAndDisable` | `internal/auth/auth_test.go` |
| 19 | `TestRawProxyErrorsPauseAndAreNeverNotFound` | `internal/proxytest/raw_test.go` |
| 19 | `TestAPIAccountsAndTokens` | `internal/server/api_test.go` |
| 19 | `TestWebPages` | `internal/server/ui_test.go` |
| 18 | `TestRaceOfHoldAndCollect` | `internal/blob/blob_test.go` |
| 18 | `TestAccess` | `internal/server/server_test.go` |
| 17 | `TestCertificateIsReadAgain` | `cmd/godepot/tls_test.go` |
| 17 | `TestHsmgateDownIsAnswerableAndNotRepeated` | `internal/seal/hsmgate_test.go` |
| 17 | `TestCredentialsByTheAPI` | `internal/server/credentials_test.go` |
| 16 | `TestNPMLogin` | `internal/proxytest/npm_test.go` |
| 16 | `TestATrustedCertificateGivenThroughTheAPI` | `internal/server/ldapca_test.go` |
| 16 | `TestCredentialsFromFiles` | `internal/upstream/credentials_test.go` |
