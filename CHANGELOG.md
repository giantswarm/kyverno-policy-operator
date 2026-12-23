# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.0.0] - 2026-12-23

### Fixed

- Replace the deprecated `Result.Requeue` field with `RequeueAfter`. A PolicyManifest whose ClusterPolicy is not cached yet now retries after 10s instead of relying on the deprecated immediate-requeue flag.
- Fix failing `pre-commit` CI check on `main` by replacing the deprecated Kyverno `AddToScheme` scheme registrations with `Install`, and asserting on `Result.RequeueAfter` instead of the deprecated `Result.Requeue` in controller tests.
- Legacy `kyverno.io/v2` PolicyExceptions pick up rules added to a ClusterPolicy, including `status.autogen` rules, as soon as the ClusterPolicy changes.
- Create the legacy chart-operator bypass for ClusterPolicy rules that write their kind as `group/version/Kind`, such as `kyverno.io/v2/PolicyException`.
- Keep every matching ClusterPolicy's entry in the legacy chart-operator bypass. Policies used to overwrite each other's entries.
- Rebuild the legacy chart-operator bypass from all ClusterPolicies on every reconcile, so it is complete after a restart, drops deleted or no longer matching policies, and is deleted when none match.
- Log the ClusterPolicy, PolicyException and PolicyManifest controllers' messages, which were dropped.
- Legacy exceptions for a `group/version/Kind` Deployment or CronJob target now also cover its ReplicaSets or Jobs, as plain `Kind` targets do.
- An empty target name no longer crashes the operator. Empty names are skipped, and a target with only empty names exempts nothing.
- Never write a CEL PolicyException whose match condition is over CEL's 100,000-character limit. Kyverno cannot compile it, then ignores every later change to that policy's exceptions and, after a restart, does not load the policy at all. The gspolex reports `TargetsTranslated=False` with reason `ExpressionTooLarge`.
- Write many target names as one `exists()` over a list, so long name lists stay far below that limit.
- Chart: set `automountServiceAccountToken: false` on the ServiceAccounts and mount the token on the pods instead, so upgrades pass the `restrict-sa-automount-sa-token` policy.
- Bump `github.com/sigstore/cosign/v3` to v3.1.6 for CVE-2026-154345, which fails the nancy scan.

### Changed

- Chart: the CRD adoption hook hands the `policyexceptions`, `policymanifests` and `automatedexceptions` CRDs to the `policy-api-crds` release when they exist; it used to relabel only `policyexceptions`. The bundled CRDs, installed only with `crds.install: true` (default `false`), now match policy-api v1.0.0, so installing them no longer drops `match` and the namespace rule.
- Require policy-api v1.0.0, which adds the gspolex namespace rule: every target needs a namespace that is not empty or made only of `*` and `?`, so a gspolex can no longer exempt a kind in every namespace or a cluster-scoped kind other than `Namespace`.
- Bump `github.com/sigstore/cosign/v3` to v3.1.7 for CVE-2026-154345.
- Raise the `golangci-lint` pre-commit hook timeout from 300s to 600s. This repo's lint run costs ~320s on GitHub-hosted runners, so the hook exited 4 with `Timeout exceeded` while reporting 0 issues.
- Regenerate values.schema.json for the strict schema configuration.
- Clarify that `--legacy-exceptions=false` deletes the `kyverno.io/v2` PolicyExceptions generated from Giant Swarm PolicyExceptions and the legacy chart-operator bypass, but not those generated from PolicyManifests.
- Expose `--enable-policy-manifests` as Helm `policyOperator.enablePolicyManifests` (default `false`).
- Pin `github.com/open-policy-agent/opa` to v1.20.2 and `github.com/gobwas/glob` to v0.2.3: Kyverno v1.19 does not build with glob v1, which newer opa releases need.
- Use the multi-arch `docker-kubectl` image `1.36.4` (was the amd64-only `1.32.0`) for the CRD install and CRD adoption hook Jobs, so they also run on arm64 nodes.

### Added

- Add `.golangci.yml` so `goconst` does not flag repeated fixture strings in table-driven tests.
- Write a `policies.kyverno.io/v1` PolicyException next to the `kyverno.io/v2` one per Giant Swarm PolicyException, plus a CEL chart-operator bypass, so exceptions survive the move to CEL policies. New `--legacy-exceptions` switch (Helm `policyOperator.legacyExceptions`); the operator starts without the legacy Kyverno CRDs. See [docs](docs/cel-policy-exceptions.md) and [#306](https://github.com/giantswarm/kyverno-policy-operator/pull/306).
  - `targets[].match`: `Workload` (default) keeps `name*` matching and the derived ReplicaSets, Jobs and Pods; `Exact` matches names as written, only for the target kind.
  - `--destination-namespace` takes a comma-separated list; exceptions are written next to each gspolex.
  - `--cel-only-namespaces` (Helm `policyOperator.celOnlyNamespaces`): gspolexes there get only the `policies.kyverno.io` PolicyException.
  - The gspolex status reports `unresolvedPolicies`, `unsupportedTargetKinds` and a `PoliciesResolved` condition (`Resolved`, `NotMigrated`, `PolicyNotFound`).
  - Adds migration metrics and a `monitoring.podMonitor`. CEL match conditions need Kubernetes 1.28 or newer.

## [0.2.3] - 2026-07-30

### Fixed

- Add example PolicyExceptions CR for docs auto generated content.

## [0.2.2] - 2026-02-25

### Changed

- Use `.Chart.AppVersion` instead of `.Chart.Version` for the deployment image.

## [0.2.1] - 2026-02-24

### Changed

- Add `--overwrite` flag to `adopt-crds` post-upgrade job.
- Change `adopt-crds` adopt annotations to `policy-api-crds`.

## [0.2.0] - 2026-02-23

### Added

- Add `io.giantswarm.application.audience` and `io.giantswarm.application.managed` chart annotations for Backstage visibility.
- Add PodLogs for log collection.
- Push to the `default` catalog.

### Changed

- Migrate chart metadata annotations to OCI-compatible format.

## [0.1.6] - 2025-10-21

### Changed

- Updated RBAC rules to include `policyexceptions/finalizers` for managing `.metadata.ownerReferences.blockOwnerDeletion`.
- Change CRD labels for easy adoption in the future.
- Remove PolicyManifest CRD.

## [0.1.5] - 2025-08-19

### Changed

- Resolve updated code linter findings.
- Update Kyverno API to v1.14.4.
- Gate PolicyManifest controller to avoid reconciliation when there is no PolMO running.

## [0.1.4] - 2025-01-31

### Changed

- Add validation before creating empty PolicyExceptions.

## [0.1.3] - 2025-01-29

### Changed

- Disable CRD install job and let them be installed by `policy-meta-operator`.

## [0.1.2] - 2025-01-28

### Changed

- Updated CRDs and fixed labels and annotations for `policy-meta-operator` deployment.

## [0.1.1] - 2025-01-20

### Changed

- Re enabled CRD install job.

## [0.1.0] - 2025-01-20

### Added

- Added the `policymanifest_controller`.

### Changed
- Disabled logger development mode to avoid panicking
- Changed the functions in `utils.go`
- Changed the `policyexception_controller` and `clusterpolicy_controller` to use `policy_api`.
- Disable PSPs.

## [0.0.7] - 2024-01-16

### Changed

- Update Kyverno `PolicyExceptions` to v2beta1

## [0.0.6] - 2023-12-11

### Changed

- Configure `gsoci.azurecr.io` as the default container image registry.

## [0.0.5] - 2023-11-10

### Changed

- Add `CiliumNetowrkPolicy`.

## [0.0.4] - 2023-10-31

### Changed

- Add `ClusterPolicy` controller to automatically exclude `chart-operator` ServiceAccount from custom policies.

## [0.0.3] - 2023-10-24

### Changed

- Set destination namespace to be `policy-exceptions`.

## [0.0.2] - 2023-10-10

### Changed

- Run preinstall job as non-root.

## [0.0.1] - 2023-10-05

- First release of the Kyverno Policy Operator App.

[Unreleased]: https://github.com/giantswarm/kyverno-policy-operator/compare/v1.0.0...HEAD
[1.0.0]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.2.3...v1.0.0
[0.2.3]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.2.2...v0.2.3
[0.2.2]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.6...v0.2.0
[0.1.6]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.5...v0.1.6
[0.1.5]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.7...v0.1.0
[0.0.7]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.6...v0.0.7
[0.0.6]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.5...v0.0.6
[0.0.5]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.4...v0.0.5
[0.0.4]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.3...v0.0.4
[0.0.3]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.2...v0.0.3
[0.0.2]: https://github.com/giantswarm/kyverno-policy-operator/compare/v0.0.1...v0.0.2
[0.0.1]: https://github.com/giantswarm/kyverno-policy-operator/releases/tag/v0.0.1
