# Tenant trust model

The allowlist is a trust decision, not a convenience setting. This document
states the trust model, why it is true in 1.7, and what it costs. For the
short decision-shaped version see
[allnamespaces-design.md](allnamespaces-design.md#8-security-model).

## Trust level

A namespace in which a DPA can be created must be treated as
`openshift-adp`-equivalent: a path to cluster-admin for everyone who can
create OADP custom resources there. Two reasons:

1. Creating a DPA makes the operator reconcile a tenant `velero`
   ServiceAccount bound to the near-cluster-admin, cluster-wide `oadp-velero`
   ClusterRole — including `securitycontextconstraints use privileged`.
2. Any pod in the namespace can then run as that ServiceAccount.

The exposure is anyone who can create pods in an allowlisted namespace, not only the creators of OADP custom resources.

The allowlist decides which namespaces hold this trust and nothing more; it is
not a mechanism for admitting untrusted users. An allowlisted tenant DPA
equals a cluster-admin-equivalent workload.

```mermaid
flowchart LR
    A[edit holder in allowlisted namespace] --> B[Create DPA]
    B --> C[Operator reconciles tenant velero SA]
    C --> D[SA bound to oadp-velero ClusterRole]
    D --> E[Run a pod as the velero SA]
    E --> F[Near-cluster-admin access]
```

## Why this is true today: OLMv0 role aggregation (CVE-2026-133354)

OLM generates a ClusterRole per API an operator provides and labels it
`aggregate-to-admin` / `aggregate-to-edit` / `aggregate-to-view`, folding it
into the built-in roles. Nothing in the OADP bundle opts out, so every `edit`
holder in an allowlisted namespace can create/read DPA, DPT, and CloudStorage —
and can build the path above. Treat this as the expected exposure, not an
anomaly.

## The supported path: explicit RBAC

Least-privilege tenant access means explicit, per-namespace binds of the
editor/viewer ClusterRoles that ship in `config/rbac/` — for example
`dataprotectionapplication_editor_role.yaml` / `_viewer_role.yaml` and their
CloudStorage/DPT equivalents.

Cluster administrators who want aggregation off cluster-wide under the
CVE-2026-133354 mitigation (`OLMConfig spec.features.roleAggregation: {disable: true, enableAPIs: ...}`)
must not add OADP APIs to `enableAPIs`. That mitigation is cluster-wide and
affects every operator; it is the cluster admin's lever, not OADP's.

Under OLMv1, aggregation does not exist, and explicit binds are the only
path. Tenant documentation must assume them.

## Image and spec overrides are ignored for tenant DPAs

Outside the operator namespace, `spec.unsupportedOverrides` is not honored at
all (it exists to run arbitrary images as velero/node-agent); the DPA
reconciles with release images and reports the ignored keys on the
`UnsupportedOverridesIgnored` condition (reason `OperandNotAllowed`) with a
warning event. The operator namespace keeps `unsupportedOverrides` as the
deliberate escape hatch.

## CloudStorage bucket ownership

In the operator namespace the operator's STS/WIF identity is used for bucket
operations. In tenant namespaces the operator must use the tenant's own
`creationSecret`; the operator never issues bucket operations with its own
credentials from a tenant namespace. The operator never adopts a bucket it
does not own — ownership is an `oadp_owned` tag/label written at bucket
creation — and never marks ready, re-tags, or deletes unowned buckets in a
tenant namespace (it tags at creation and adopts only tagged buckets). The
operator namespace keeps its existing adopt-existing-buckets behavior so
installs pointing at pre-existing buckets do not break on upgrade.

```mermaid
flowchart TD
    CR[CloudStorage CR] --> EXISTS{Bucket exists?}
    EXISTS -->|no| CREATE[Operator creates bucket, tagging it oadp_owned]
    CREATE --> READY[BucketReady=True]
    EXISTS -->|yes| MODE{namespace}
    MODE -->|operator namespace| ADOPT[Adopt without tag check]
    MODE -->|tenant namespace| OWNED{oadp_owned tag present?}
    OWNED -->|yes| ADOPT
    OWNED -->|no| REFUSE[Refuse; BucketReady=False BucketNotOwned; no tags modified]
    ADOPT --> READY
```

## Credentials in tenant secrets

CloudStorage and DPT reconcile inside the operator pod.
A `web_identity_token_file` or other federated-token path in a tenant
`creationSecret` would resolve to the operator ServiceAccount token, not the
tenant's.
In tenant namespaces the operator must refuse such credentials outright —
refusing, not skipping, the standardized STS flow.
Static keys in a tenant `creationSecret` are the supported path; STS for
backup storage is unaffected because velero runs in the tenant namespace with
a projected token for `system:serviceaccount:<ns>:velero`.

## What stays true regardless

- The allowlist gate runs before any tenant-custom-resource reconcile; operand rejection,
  DPT own-namespace PVC scoping, and CRB revocation bound what a *trusted*
  tenant can break.
- None of this makes a tenant namespace safe for untrusted users. It stops
  operations a tenant was never meant to have; it does not sandbox a tenant
  that has legitimate cluster-admin-equivalent power by design.

## Threat model anchor

Threat | OADP mechanism
--- | ---
Tenant aims the operator at an admin-owned bucket and deletes it | `oadp_owned` tag gate on adopt/delete paths; tenant creationSecret required; operator STS never usable from tenant namespaces
Tenant runs arbitrary image as velero with cluster-admin RBAC | `unsupportedOverrides` ignored outside the operator namespace; reconcile stops at release images
Tenant snapshot-deletes admin-namespace data | DPT may only target PVCs in its own namespace (outside operator namespace)
Non-admin backup exfiltration via NAC | NAC/VMFR are operator-namespace-only; tenants get `OperandNotAllowed`
Stale CRB grants tenant cluster access after offboarding | allowlist removal revokes the namespace's workload CRBs within one reconcile

The math is done; the question that remains is procedural: how an existing
multi-install customer gets from here to one operator.
[Next: multi-install-migration.md](multi-install-migration.md)
