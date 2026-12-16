# Verify a release

How-to. For releases made by the release workflow, **0.7.1 and later**: 0.6.0 and 0.7.0 have no files and no image. Nothing here needs a key of the project: the signatures are **keyless**, bound to the identity of the release workflow in this repository, and recorded in the public Sigstore log. You need `cosign` and `gh`.

The identity to expect: `https://github.com/zystem/godepot/.github/workflows/release.yml@refs/tags/vX.Y.Z`, issued by `https://token.actions.githubusercontent.com`. The commands below are those for 0.7.1, with what they printed.

## The binary

Download `godepot_0.7.1_linux_<arch>.tar.gz`, `checksums.txt` and `checksums.txt.sigstore.json` from the [release](https://github.com/zystem/godepot/releases/tag/v0.7.1), then check the files against the list:

```bash
sha256sum -c checksums.txt --ignore-missing
```

```
godepot_0.7.1_linux_amd64.tar.gz: OK
godepot_0.7.1_linux_arm64.tar.gz: OK
```

that the list was signed by the release workflow:

```bash
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/zystem/godepot/.github/workflows/release.yml@refs/tags/v0.7.1" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
```

```
Verified OK
```

and the build provenance (which repository and workflow made the file):

```bash
gh attestation verify godepot_0.7.1_linux_amd64.tar.gz -R zystem/godepot
```

The end of what it prints (the lines before it name the policy; a script, not a terminal, sees nothing and the exit code 0):

```
✓ Verification succeeded!

The following 1 attestation matched the policy criteria

- Attestation #1
  - Build repo:..... zystem/godepot
  - Build workflow:. .github/workflows/release.yml@refs/tags/v0.7.1
  - Signer repo:.... zystem/godepot
  - Signer workflow: .github/workflows/release.yml@refs/tags/v0.7.1
```

## The image

```bash
docker run --rm --read-only --cap-drop ALL ghcr.io/zystem/godepot:0.7.1 version
```

```
godepot 0.7.1
```

```bash
cosign verify ghcr.io/zystem/godepot:0.7.1 \
  --certificate-identity "https://github.com/zystem/godepot/.github/workflows/release.yml@refs/tags/v0.7.1" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The beginning of what it prints (the claims, as JSON, follow and are cut):

```

Verification for ghcr.io/zystem/godepot:0.7.1 --
The following checks were performed on each of these signatures:
  - The cosign claims were validated
  - Existence of the claims in the transparency log was verified offline
  - The code-signing certificate was verified using trusted certificate authority certificates
```

```bash
gh attestation verify oci://ghcr.io/zystem/godepot:0.7.1 -R zystem/godepot
```

It prints the same end as for the binary.

## The chart

From 0.10.0 on, the chart is published as an OCI artifact with the same signature and attestation as the image (`ghcr.io/zystem/charts/godepot`). Replace `X.Y.Z`:

```bash
cosign verify ghcr.io/zystem/charts/godepot:X.Y.Z \
  --certificate-identity "https://github.com/zystem/godepot/.github/workflows/release.yml@refs/tags/vX.Y.Z" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/zystem/charts/godepot:X.Y.Z -R zystem/godepot
helm pull oci://ghcr.io/zystem/charts/godepot --version X.Y.Z
```

The same words as for the image are printed. Run on 2026-12-14 against 0.10.0, the first release with a chart: every command printed what the image's did (see the record below). The chart from the registry was also installed in a cluster, `--dry-run=server` first, and served a write and a read ([install-kubernetes.md](install-kubernetes.md), 2026-12-14).

## The provenance bundle and the SLSA level

From the release after 0.11.1, the release has one more asset, `godepot_X.Y.Z.intoto.jsonl`: the signed provenance of the archives and the chart file, as JSON lines (the same attestations that `gh attestation verify` finds on GitHub, kept next to the files). Check a file against it with no network call to GitHub's attestation store:

```bash
gh attestation verify godepot_X.Y.Z_linux_amd64.tar.gz -R zystem/godepot --bundle godepot_X.Y.Z.intoto.jsonl
```

The release workflow does the same checks **before it makes the release**: `tools/release/verify.py` runs `gh attestation verify` for the image, the chart and both archives, asking for the signer workflow `zystem/godepot/.github/workflows/release.yml` and the ref of the tag. A subject that cannot be verified stops the release.

**The level is SLSA Build L2**: the build runs on GitHub's own runner and the provenance is signed by GitHub's attestation service, so a user can tell which workflow of which repository, and which commit, made a file. It is **not claimed to be L3**: the steps of the workflow are the project's own and are not in a reusable workflow that they cannot change. **Not run:** this section describes the workflow as written; it has not run for a tag yet, and `tools/release/check.py` tests the scripts with a stand-in for `gh`. The first release that carries it will be recorded below.

## The tag

The tags are annotated and **not signed**.

## The build is repeatable

The same source with the same Go version gives the same bytes, and CI checks it on every change (`reproducible` in `ci.yml`). The script of the tag, `tools/release/package.py X.Y.Z DIR` (`package.sh` in the tags up to `v0.11.1`; use the one that the tag has), run in a clean checkout of the tag with the Go version of `go.mod`, makes the archives of the release again: compare their SHA-256 with `checksums.txt`. The program inside is the same in both scripts; the archives of `package.py` differ in bytes from those of `package.sh` (Python's gzip is not GNU gzip), so the archives of a tag are made again only with the script that the tag has. `tools/release/check.py` (run by `reproducible` in `ci.yml`) makes the archives twice and compares them byte for byte.

**0.7.1, arm64, does not compare.** The program in that archive is stamped as built from a changed tree (`go version -m` shows `v0.7.1+dirty`, `vcs.modified=true`): the workflow wrote the amd64 archive into the checkout before it built arm64. The source was that of the tag; the stamp makes the bytes differ. The amd64 archive compares. Fixed in 0.8.0: both archives of 0.8.0 compare, and `go version -m` shows, for each program:

```
	mod	github.com/zystem/godepot	v0.8.0	
	build	vcs.revision=1230d8c7ef82d852324e72d70d78632c3a5febbb
	build	vcs.modified=false
```

(cut: only these lines of its output.) Make the archives in a clone of the tag (`git clone --branch vX.Y.Z`): in a `git worktree` of it, Go can fail to read the state of the tree and stop with `error obtaining VCS status`.

## What was run

2026-11-28, on linux/amd64 with `cosign` 3.0.2, against 0.7.1: every command above; `cosign verify-blob` also for both archives and the bill of materials (each `Verified OK`), and with the identity of another tag (refused); the image pulled with no login; the amd64 archive made again, byte for byte the same. **Not run:** the arm64 program or image on an arm64 machine.

2026-12-09, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.11, against 0.8.0: every command above, with `0.8.0` in place of `0.7.1`; each printed what is shown here. Also: `cosign verify-blob` for both archives and the bill of materials (each `Verified OK`), and with the identity of `v0.7.1` (refused: `expected SAN value ... got ...@refs/tags/v0.8.0`); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); the image pulled with no login, its index lists linux/amd64 and linux/arm64; **both** archives made again in a clone of the tag, byte for byte the same as `checksums.txt`. **Not run:** the arm64 program or image on an arm64 machine (this machine cannot run arm64 programs: `exec format error`).

2026-12-10, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.11, against 0.9.0 (published 2026-12-09T23:13:51Z): `sha256sum -c` for both archives (each OK); `cosign verify-blob` for `checksums.txt`, both archives and the bill of materials (each `Verified OK`), and for `checksums.txt` with the identity of `v0.8.0` (refused: no matching CertificateIdentity); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); the image `ghcr.io/zystem/godepot:0.9.0` (`sha256:3322717b33760b419df597512c420b2eff83260c9ddffd46559e97f29e289aa9`) pulled after `docker logout`, `version` prints `godepot 0.9.0`, `cosign verify` and `gh attestation verify oci://…` passed (exit code 0); **both** archives made again with `tools/release/package.sh` in a clone of the tag, byte for byte the same as the published ones (`cmp`); both programs show `vcs.revision=ae3cd9dc…`, `vcs.modified=false`. **Not run:** the arm64 program or image on an arm64 machine (this machine cannot run arm64 programs); the platforms listed by the index of the image.

2026-12-12, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.12, against 0.9.1 (tag on `4757a32`, published 2026-12-12T10:05:51Z; a pre-release): `sha256sum -c` for both archives (each OK); `cosign verify-blob` for `checksums.txt`, both archives and the bill of materials (each `Verified OK`), and for `checksums.txt` with the identity of `v0.9.0` (refused: no matching CertificateIdentity); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); the image `ghcr.io/zystem/godepot:0.9.1` (`sha256:b43f7c855ddd4d86e31d2145e14cab59401d79924f73917f38a86a219be74144`) pulled after `docker logout`, `version` prints `godepot 0.9.1`, `cosign verify` and `gh attestation verify oci://…` passed (exit code 0), and the index of the image lists linux/amd64 and linux/arm64; **both** archives made again with `tools/release/package.sh` in a clone of the tag, byte for byte the same as the published ones (`cmp`); both programs show `vcs.revision=4757a322…`, `vcs.modified=false`, and Go 1.26.12. **Not run:** the arm64 program or image on an arm64 machine (this machine cannot run arm64 programs).

2026-12-14, on linux/amd64 with `cosign` 3.0.2, against 0.10.0 (tag on `fd2f655`, published 2026-12-14T00:52:36Z; a pre-release): the workflow `release` passed (`ci` and `publish`), the first with the chart step. `cosign verify` of the image (digest `sha256:d75649ab…`) and of the chart `ghcr.io/zystem/charts/godepot:0.10.0` (digest `sha256:6e771a1b…`) with the identity of the workflow at the tag and the issuer of GitHub Actions: both verified. `gh attestation verify` of the chart exited 0 and showed one attestation whose signer is the workflow at `refs/tags/v0.10.0`. `helm pull` of the chart worked; the manifest of the chart answered `200` with an anonymous token, so the package is public. `cosign verify-blob` of `godepot-0.10.0.tgz` with its `.sigstore.json`: `Verified OK`, and the file is byte for byte the one `helm pull` gave. `helm template` of the pulled chart gave the image `ghcr.io/zystem/godepot:0.10.0`. The archives and the image were checked the same day, below. Nothing else of the chart is left: it was installed in a cluster, recorded in [install-kubernetes.md](install-kubernetes.md).

2026-12-14, later, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.12, against 0.10.0 again, for the archives and the image: `sha256sum -c checksums.txt` (both archives OK); `cosign verify-blob` for `checksums.txt`, both archives and the bill of materials (each `Verified OK`), and for `checksums.txt` with the identity of `v0.9.1` (refused: no matching CertificateIdentity); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); the image `ghcr.io/zystem/godepot:0.10.0` (`sha256:d75649ab…`) pulled with an empty Docker configuration (no login), `version` prints `godepot 0.10.0`, `gh attestation verify oci://…` exit code 0, and the index lists linux/amd64 and linux/arm64; **both** archives and `checksums.txt` made again with `tools/release/package.sh` in a clone of the tag, byte for byte the same as the published ones (`cmp`); both programs show `vcs.revision=fd2f655b…`, `vcs.modified=false`, and Go 1.26.12. The arm64 archive was also run on an arm64 machine (Debian 13, `aarch64`, no Docker): downloaded there, `sha256sum -c` OK, the file is `ELF 64-bit LSB executable, ARM aarch64`, statically linked, `godepot version` prints `godepot 0.10.0`, and `validate` with no settings names the missing ones (`GODEPOT_RQLITE_URL is required`, `GODEPOT_BLOBGATE_URL is required`). **Not run:** godepot serving on arm64 against a rqlite and a blobgate, and the arm64 image (that machine has no container runtime).

2026-12-14, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.12, against 0.11.0 (tag on `36c947c`, published 2026-12-14T04:49:11Z; a pre-release): the workflow `release` passed (`ci` and `publish`). `sha256sum -c` for both archives (each OK); `cosign verify-blob` for `checksums.txt`, both archives, the bill of materials and the chart file `godepot-0.11.0.tgz` (each `Verified OK`), and for `checksums.txt` with the identity of `v0.10.0` (refused); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); `cosign verify` of the image (`sha256:d8a128fa…`) and of the chart `ghcr.io/zystem/charts/godepot:0.11.0` (`sha256:d5b35f2e…`) with the identity of the workflow at the tag, and `gh attestation verify oci://…` of both (exit code 0); the manifest of the chart answered `200` with an anonymous token; `helm pull` of the chart gave a file byte for byte the one in the release, `appVersion` 0.11.0, and `helm template` of it gives the image `ghcr.io/zystem/godepot:0.11.0`; the image pulled with an empty Docker configuration (no login): `version` prints `godepot 0.11.0` and the index lists linux/amd64 and linux/arm64; **both** archives and `checksums.txt` made again with `tools/release/package.sh` in a clone of the tag, byte for byte the same as the published ones (`cmp`), both programs showing `vcs.revision=36c947cc…`, `vcs.modified=false`, Go 1.26.12; the arm64 archive downloaded to an arm64 machine (Debian 13, `aarch64`): `sha256sum -c` OK, `godepot version` prints `godepot 0.11.0`. **Not run:** godepot serving on arm64, the arm64 image, an install of the chart 0.11.0 in a cluster.

2026-12-15, on linux/amd64 with `cosign` 3.0.2 and Go 1.26.12, against 0.11.1 (tag on `3a196c7`, published 2026-12-14T22:03:13Z; a pre-release): the workflow `release` passed (`ci` and `publish`). `sha256sum -c` for both archives (each OK); `cosign verify-blob` for `checksums.txt`, both archives, the bill of materials and the chart file `godepot-0.11.1.tgz` (each `Verified OK`), and for `checksums.txt` with the identity of `v0.11.0` (refused); `gh attestation verify` for both archives (exit code 0), and with `--signer-workflow` set to `ci.yml` (refused, exit code 1); `cosign verify` of the image (`sha256:fabb0edb…`) and of the chart `ghcr.io/zystem/charts/godepot:0.11.1` (`sha256:d5ebb3e7…`) with the identity of the workflow at the tag, and `gh attestation verify oci://…` of both (exit code 0); the manifest of the chart answered `200` with an anonymous token; `helm pull` gave a file byte for byte the one in the release, `appVersion` 0.11.1, and `helm template` of it shows `enableServiceLinks: false` and the image `ghcr.io/zystem/godepot:0.11.1`; the image pulled with an empty Docker configuration (no login): `version` prints `godepot 0.11.1` and the index lists linux/amd64 and linux/arm64; **both** archives and `checksums.txt` made again with `tools/release/package.sh` in a clone of the tag, byte for byte the same as the published ones (`cmp`), both programs showing `vcs.revision=3a196c7d…`, `vcs.modified=false`, Go 1.26.12; the arm64 archive downloaded to an arm64 machine (Debian 13, `aarch64`): `sha256sum -c` OK, `godepot version` prints `godepot 0.11.1`. **Not run:** godepot serving on arm64, the arm64 image, an install of the chart 0.11.1 in a cluster.
