# Cut a release

How-to. A release is a tag; the workflow `.github/workflows/release.yml` does the rest.

1. In a pull request: update [supported-versions.md](supported-versions.md); move what is under `## [Unreleased]` in [CHANGELOG.md](../CHANGELOG.md) to `## [X.Y.Z] - <date>` (that text is the text of the release; the workflow stops before publishing anything when the section is missing), and bring the README's status and [status.md](status.md) up to date. Merge it and wait for `ci` on `main` to be green.
2. Tag that commit and push the tag:

   ```bash
   git tag -a vX.Y.Z -m "godepot X.Y.Z" && git push origin vX.Y.Z
   ```

   It prints the new tag that was pushed.
3. The workflow runs `ci` on the tagged commit, then publishes:
   * the image `ghcr.io/zystem/godepot:X.Y.Z`, linux/amd64 and linux/arm64, with provenance and an SBOM; also `X.Y` for a version with no suffix, and `latest` from 1.0 on;
   * the chart `oci://ghcr.io/zystem/charts/godepot` at version X.Y.Z (with `appVersion` X.Y.Z, so that its image tag is the same), made by a step of `release.yml` (`helm package`, `helm push`, `cosign sign`), signed keyless, with the same provenance, and as `godepot-X.Y.Z.tgz` in the release;
   * the GitHub release with `godepot_X.Y.Z_linux_<arch>.tar.gz`, `godepot-X.Y.Z.tgz`, `checksums.txt` and `godepot.spdx.json`, each with a `.sigstore.json` (keyless signature);
   * a build provenance attestation for the image, the chart and the archives.

   A version before 1.0, or with a suffix (`vX.Y.Z-rc.1`), is marked as a pre-release.
4. Check what was published, as a user would ([verifying-releases.md](verifying-releases.md)).

The image `ghcr.io/zystem/godepot` is public (it can be pulled with no login; checked after 0.7.1). In a copy of this repository, look at the visibility of the new package: the workflow does not set it. The chart `ghcr.io/zystem/charts/godepot` was readable with no login after its first push (checked 2026-12-14, 0.10.0), but the visibility of a new package in a copy of this repository is yet to be looked at.

A tag is not moved: a release that is wrong is replaced by the next version.

## What was run

2026-11-28: the workflow, for `v0.7.1`, its first run, passed; what it published was checked as [verifying-releases.md](verifying-releases.md) says. It showed one fault (the arm64 program was stamped as built from a changed tree), fixed in `tools/release/package.sh`: the fixed script, run in a clean copy with the archives written inside it, stamped both programs as unchanged.

2026-12-08: the workflow, for `v0.8.0`, passed (`ci` and `publish`); the first run of the fixed script in the workflow. On 2026-12-09 what it published was checked as [verifying-releases.md](verifying-releases.md) says: both programs are stamped as unchanged, and both archives, made again from the tag, are byte for byte the same as the published ones. **Not run:** a tag with a suffix, a version from 1.0 on (`latest`).

2026-12-10: the workflow, for `v0.9.0` (tag on `ae3cd9d`, published 2026-12-09T23:13:51Z), passed; what it published was checked as [verifying-releases.md](verifying-releases.md) says (every check passed; both archives made again from the tag are byte for byte the same as the published ones).

2026-12-12: the workflow, for `v0.9.1` (tag on `4757a32`, published 2026-12-12T10:05:51Z), passed (`ci` and `publish`); what it published was checked as [verifying-releases.md](verifying-releases.md) says (every check passed; both archives made again from the tag are byte for byte the same as the published ones).

2026-12-14: the workflow, for `v0.10.0` (tag on `fd2f655`, published 2026-12-14T00:52:36Z), passed (`ci` and `publish`), the first with the chart. What it published was checked as far as [verifying-releases.md](verifying-releases.md) records: the signatures of the image, the chart and the chart file, the attestation of the chart, an anonymous pull of the chart. The step of the chart (`helm login`, `helm push`, the digest from its output, `cosign sign`) worked as it stands.

The same day the archives of 0.10.0 were checked too: the checksums, the signatures, the attestations, the image pulled with no login, and both archives made again from the tag, byte for byte the same as the published ones ([verifying-releases.md](verifying-releases.md)).

2026-12-14: the workflow, for `v0.11.0` (tag on `36c947c`, published 2026-12-14T04:49:11Z), passed (`ci` and `publish`). What it published was checked as [verifying-releases.md](verifying-releases.md) says: the checksums, the signatures and attestations of the archives, the image and the chart, an anonymous pull of both, both archives made again from the tag byte for byte, and the arm64 archive run on an arm64 machine.

2026-12-14: the workflow, for `v0.11.1` (tag on `3a196c7`, published 2026-12-14T22:03:13Z), passed (`ci` and `publish`). What it published was checked as [verifying-releases.md](verifying-releases.md) says: the checksums, the signatures and attestations of the archives, the image and the chart, an anonymous pull of both, both archives made again from the tag byte for byte, and the arm64 archive run on an arm64 machine.

2026-12-15: the scripts of the release are Python now (`tools/release/notes.py` and `package.py` in place of `notes.sh` and `package.sh`, no bash). Run: `notes.py` printed the same text as `notes.sh` for 0.11.1 and 0.9.0 (`cmp`), and failed with no section for a version that is not in the changelog; `package.py` made both archives twice, byte for byte the same, and the programs inside are the same as those of `package.sh` at the same commit (`cmp`, amd64 and arm64); the archives themselves differ in bytes from `package.sh`'s (Python's gzip is not GNU gzip). `tools/release/check.py` runs these checks and writes JUnit XML; CI runs it in `reproducible`. **Not run:** the workflow `release` with the new scripts (the first tag after this change is their first run), and the archives of an old tag with `package.py` (they are made again with the script of that tag).
