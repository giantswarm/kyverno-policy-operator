# CEL PolicyExceptions

Kyverno is moving policies from `kyverno.io/v1` ClusterPolicies to CEL-based Policy Types under
`policies.kyverno.io` (`ValidatingPolicy`, `ImageValidatingPolicy`, ...). To keep exceptions working
through that migration, the operator writes up to two Kyverno PolicyExceptions per Giant Swarm
PolicyException (gspolex), both named after it:

- `kyverno.io/v2`, listing the policies that exist as ClusterPolicies, with their rules. Written only
  while `--legacy-exceptions` is enabled.
- `policies.kyverno.io/v1`, listing every policy. The policy's kind is resolved from the cluster
  (`ValidatingPolicy`, `MutatingPolicy` or `ImageValidatingPolicy`). When no matching CEL policy
  exists yet, it falls back to `ValidatingPolicy` and the gspolex status lists the name as
  unresolved (see [Status](#status)).

Both are written next to the gspolex, in its namespace.

## Namespaces

- **`--destination-namespace`** (Helm `policyOperator.destinationNamespace`) lists the namespaces
  whose gspolexes are reconciled, comma-separated. A gspolex in any other namespace is skipped, and
  exceptions it got before stay until it is deleted. PolicyManifests are written to the first
  namespace in the list.
- **`--cel-only-namespaces`** (Helm `policyOperator.celOnlyNamespaces`, a list) gives the gspolexes
  in those namespaces only the `policies.kyverno.io/v1` PolicyException. A `kyverno.io/v2` one
  generated for them before is deleted. Status is written as usual. A namespace must also be in
  `--destination-namespace` to be reconciled at all; the operator logs one that is not at startup.
- **`--legacy-exceptions=false`** does the same for every namespace, and also deletes the legacy
  chart-operator bypass (see [`--legacy-exceptions`](#--legacy-exceptions)).

exception-recommender writes its bridges to `policy-exceptions-migrated`. They only take effect
when that namespace is in both lists. Their legacy source keeps covering the ClusterPolicies, so a
bridge only needs the CEL exception:

```yaml
policyOperator:
  destinationNamespace: "policy-exceptions,policy-exceptions-migrated"
  celOnlyNamespaces:
    - policy-exceptions-migrated
```

kyverno-app's `restrict-polex-namespaces` policy denies PolicyExceptions outside its allowed
namespaces, so add the bridge namespace there too (kyverno-app `policyExceptions.allowedPolexNamespaces`).

When a ClusterPolicy is deleted, for example while it is being replaced, the `kyverno.io/v2`
PolicyException keeps its entry for that policy, with the rules it had, until the ClusterPolicy is
back. It is never deleted just because its ClusterPolicies are missing, only when legacy exceptions
are switched off, the gspolex is deleted, or none of its policies exists as a ClusterPolicy or has
an entry.

`--background-mode` (Helm `policyOperator.exceptionBackgroundMode`) only applies to the
`kyverno.io/v2` PolicyExceptions; `policies.kyverno.io/v1` PolicyExceptions have no such setting.

## Watches

The operator watches ClusterPolicies, so a new rule or `status.autogen` change is picked up right
away. It also watches `ValidatingPolicy`, `ImageValidatingPolicy` and `MutatingPolicy`: when one is
created or deleted, the gspolexes that list its name are reconciled. A kind whose CRD is not
installed (in version `v1`) when the operator starts is not watched until the next restart; the
periodic reconcile, every 5 minutes, still picks it up.

Status-only changes of a gspolex do not trigger a reconcile.

## What a target covers

Each target has a `match` field, `Workload` (the default, also when empty) or `Exact`. Both
exceptions follow it the same way:

- **`Workload`** keeps the legacy behaviour: the named workload and what it creates. Every name is
  cut to 58 characters and gets a trailing `*`, so `app` matches `app`, `app-1` and `app10`. It
  applies to the target kind and to the kinds its controller creates: ReplicaSet and Pod for a
  Deployment, Job and Pod for a CronJob, and Pod for any other kind but Pod.
- **`Exact`** matches the names as written, and only the target kind. `*` and `?` are wildcards,
  anchored at both ends: `app-*` matches `app-1` but not `my-app-1`. Use it when the target kind is
  the only kind to exempt, for example a Pod with a fixed name.

```yaml
targets:
- kind: Deployment
  namespaces: [default]
  names: [my-custom-operator]        # Workload: also its ReplicaSets and Pods
- kind: Pod
  namespaces: [default]
  names: [debug-shell]
  match: Exact                       # only the Pod "debug-shell"
```

PolicyManifests ignore `match` and always use `Workload`.

## Other target fields in CEL exceptions

The `policies.kyverno.io/v1` PolicyException turns the targets into one CEL match condition:

- **Namespaces** are compared with the object's namespace. For target kind `Namespace` they are
  compared with the Namespace's own name, as Kyverno does: a `Namespace` target with
  `namespaces: [team-a]` matches the Namespace `team-a`. With `Workload`, the Pods derived from such
  a target are matched by their namespace. A wildcard kind such as `*` compares a Namespace by its
  name and any other object by its namespace. The gspolex CRD requires at least one namespace per
  target, none empty or made only of `*` and `?`, so objects of other cluster-scoped kinds, such as
  a `ClusterRole`, cannot be exempted.
- **Kinds** use Kyverno's format. `Deployment` matches the kind in any API group,
  `apps/v1/Deployment` also checks `apiVersion`, `v1/Pod` matches version `v1` in any group, parts
  can be wildcards, `/v1/Pod` means the core group only, and `*` matches any kind. A wildcard group
  is only possible through the bare `Kind` or `version/Kind` forms: `apps/Deployment` and
  `*/v1/Deployment` parse as subresources and are left out. A kind with a subresource, such as
  `Pod/exec`, cannot be expressed in a CEL exception: that target is left out, and the operator
  logs it.
- **DELETE requests never match**, because a CEL exception sees a null `object` for them. When
  converting a legacy rule without `operations` to a CEL policy, list `CREATE` and `UPDATE`
  explicitly, so that DELETE requests are not validated.

The match conditions use CEL optional field syntax (`?field.orValue`), so they need Kubernetes 1.28
or newer wherever Kyverno turns ValidatingPolicies into ValidatingAdmissionPolicies.

## Status

The operator writes these gspolex status fields with server-side apply, under the field manager
`kyverno-policy-operator-status`. Other tools can write other conditions under their own field
manager; the operator does not change them.

- `observedGeneration`: the `metadata.generation` the status was written for.
- `unresolvedPolicies`: the listed policies that match no CEL policy.
- `unsupportedTargetKinds`: the target kinds the CEL exception leaves out, such as `Pod/exec`.
- Condition `PoliciesResolved`:
  - `True`, reason `Resolved`: every listed policy matches a CEL policy.
  - `False`, reason `NotMigrated`: a listed policy matches only a legacy ClusterPolicy. The legacy
    exception covers it, and the CEL exception takes over once the policy is migrated.
  - `False`, reason `PolicyNotFound`: a listed policy matches no policy at all, for example a typo
    or a policy that is not installed yet. It wins over `NotMigrated`.

  The message names the policies.
- Condition `TargetsTranslated`:
  - `True`, reason `Translated`: the CEL exception holds every target.
  - `False`, reason `UnsupportedKind`: the CEL exception leaves out the kinds in
    `unsupportedTargetKinds`.
  - `False`, reason `ExpressionTooLarge`: the targets make a match condition over CEL's limit of
    100,000 characters, so the operator writes no CEL exception and deletes the one it wrote
    before. Kyverno cannot compile such an exception: it stops applying any change to the policy's
    exceptions, and after a restart it does not load the policy at all. Split the targets over
    several gspolexes. It wins over `UnsupportedKind`.

The status is written after the exceptions. If the write fails, the exceptions stay in place and
the operator retries. With an older CRD that has no status subresource, the operator only logs it.

```sh
kubectl get gspolex -A
kubectl get gspolex -n policy-exceptions my-custom-operator -o jsonpath='{.status}'
```

## Labels

Both generated exceptions are labelled `app.kubernetes.io/managed-by: kyverno-policy-operator` and
`policy.giantswarm.io/source: gspolex`. The chart-operator bypasses have `source: chart-operator`.

The operator only ever deletes a PolicyException that carries the `managed-by` label; one created
by hand or by another tool is left alone. It also never changes a `policies.kyverno.io/v1`
PolicyException without that label: if one already has the generated name, the operator logs an
error and counts it as `reason="name_taken"` instead.

## chart-operator bypass

A separate `policies.kyverno.io/v1` PolicyException, `chart-operator-generated-sa-bypass` in the
`giantswarm` namespace, exempts chart-operator's CREATE and UPDATE of the configured
`policyOperator.chartOperatorExceptionKinds` from every `ValidatingPolicy` in the cluster, mirroring
the legacy ClusterPolicy bypass. The kinds may use Kyverno's `group/version/Kind` format; the group
and version are compared too. The operator watches the bypass, so a deleted or changed bypass is rebuilt right
away.

## `--legacy-exceptions`

The `--legacy-exceptions` flag (Helm `policyOperator.legacyExceptions`, default `true`) controls
whether `kyverno.io/v2` PolicyExceptions are written at all. The operator resolves it, together with
whether the `kyverno.io` ClusterPolicy and PolicyException CRDs are installed, into one of three
modes:

- `write`: the flag is enabled and both legacy CRDs exist. `kyverno.io/v2` PolicyExceptions are
  written as before.
- `cleanup`: both legacy CRDs exist but the flag is disabled. The operator deletes the
  `kyverno.io/v2` PolicyExceptions it generated from Giant Swarm PolicyExceptions, and the legacy
  chart-operator bypass. It does not delete the ones generated from PolicyManifests
  (`gs-kpo-<name>-exceptions`): the PolicyManifest controller only runs in `write` mode, so remove
  those by hand.
- `absent`: either legacy CRD is missing. The operator does not touch `kyverno.io/v2` at all and
  starts normally without them.

The mode is chosen at startup. If the legacy CRDs are removed while the operator runs, reconciles
fail until it restarts, so roll the operator out together with Kyverno.

## Metrics

The operator exposes Prometheus metrics on the metrics endpoint (scraped by
`monitoring.podMonitor` when enabled and the PodMonitor CRD is installed):

- `kyverno_policy_operator_policyexceptions{api,source}`: generated PolicyExceptions by API
  (`legacy`/`cel`) and `policy.giantswarm.io/source` label. Exceptions without that label are not
  counted.
- `kyverno_policy_operator_dual_policyexceptions{source}`: exceptions that exist as both a
  `kyverno.io/v2` and a `policies.kyverno.io` PolicyException.
- `kyverno_policy_operator_legacy_exceptions_enabled`: whether `kyverno.io/v2` PolicyExceptions are
  being written (`1`) or not (`0`).
- `kyverno_policy_operator_unresolved_policy_refs{policy}`: gspolexes whose
  `status.unresolvedPolicies` lists the policy. It stays empty while the cluster's gspolex CRD has
  no status subresource.
- `kyverno_policy_operator_generation_errors_total{api,reason}`: errors writing or deleting generated
  PolicyExceptions (`reason`: `lookup_failed`, `apply_failed`, `delete_failed`, and for `cel` only,
  `name_taken` and `expression_too_large`).

The gauges report `0` for the sources `gspolex` and `chart-operator` when they found none; other
sources, such as exceptions written by older operator versions, only appear while they have
exceptions. Every error series starts at `0`. The `legacy` and
dual gauges are missing while the legacy CRDs are absent or the legacy list fails, and
`unresolved_policy_refs` only has series for names that are unresolved.
