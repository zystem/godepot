# The pages

Each page is of one kind: **tutorial** (one path that works), **how-to** (one task), **reference** (complete and dry), **explanation** (why), **record** (what was run or decided, with dates). The first try is in the [README](../README.md#try-it-a-few-minutes-docker-only).

| Page | Kind | About |
|---|---|---|
| [proxy-howto.md](proxy-howto.md) | how-to | a proxy of Docker Hub and a group |
| [oci-clients.md](oci-clients.md) | how-to | `helm`, `oras`, `crane`, `skopeo`, `cosign` |
| [ci-jobs.md](ci-jobs.md) | how-to | publish from CI with no stored secret |
| [ldap.md](ldap.md) | how-to | log in with LDAP or Active Directory |
| [secrets.md](secrets.md) | how-to | the passwords of upstreams and the directory, and the seal key: give, move, lose |
| [hsmgate.md](hsmgate.md) | how-to | seal those passwords and the tenant's secret with hsmgate, with no key file |
| [install-kubernetes.md](install-kubernetes.md) | how-to | install in a cluster with the chart: rqlite, blobgate, two replicas |
| [backup.md](backup.md) | how-to | back up the database and put it back; `godepot verify` |
| [production-checklist.md](production-checklist.md) | how-to | what to have done before clients depend on it |
| [tls.md](tls.md) | how-to | serve HTTPS, or not |
| [configuration.md](configuration.md) | reference | settings, commands, exit codes |
| [users-file.md](users-file.md) | reference | accounts, password hashes and rights in a YAML file |
| [settings.md](settings.md) | reference | repositories, grants, trusts, the directory |
| [api.md](api.md) | reference | the API and the audit log |
| [web.md](web.md) | reference | the web pages at `/ui/` (admin pages), and what protects them |
| [metrics.md](metrics.md) | reference | the metrics |
| [raw.md](raw.md), [oci.md](oci.md), [gomod.md](gomod.md), [pypi.md](pypi.md), [npm.md](npm.md), [maven.md](maven.md) | reference | the requests of each format |
| [proxy.md](proxy.md) | reference | how proxy and group repositories behave |
| [cleanup.md](cleanup.md) | reference | cleanup policies and the trash |
| [policy.md](policy.md) | reference | cooldown and block lists |
| [access.md](access.md) | explanation | accounts, tokens, grants |
| [blob-layer.md](blob-layer.md) | explanation | how bytes are kept, and what a crash leaves |
| [testing.md](testing.md) | how-to | run the tests and the real clients |
| [gocyclo-debt.md](gocyclo-debt.md) | reference | the functions over the limit of `gocyclo` that the linter does not check yet |
| [release.md](release.md) | how-to | cut a release |
| [verifying-releases.md](verifying-releases.md) | how-to | check what a release published |
| [status.md](status.md) | record | what is built, what was run, what is not |
| [security-requirements.md](security-requirements.md), [security-policies.md](security-policies.md), [supported-versions.md](supported-versions.md) | reference | what to expect in security, the project's rules, which release gets fixes |
| [threat-model.md](threat-model.md), [assurance-case.md](assurance-case.md) | explanation | the threats, and why the requirements are met |
| [spec.md](spec.md), [plan.md](plan.md) | record | what it will be, and in which steps |
| [step0-probes.md](step0-probes.md) | record | the first probes of blobgate |
