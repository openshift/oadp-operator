# AllNamespaces install mode and multi-tenant OADP in OpenShift

**Status:** Proposed for OADP 1.7

**Supersedes:** [archived/allnamespaces-install-mode_design.md](archived/allnamespaces-install-mode_design.md)

> **Reading path:** §1–§5 is background — motivation, OLM constraints, and the
> object model. The design itself starts at [§6 Design](#6-design).

## 1. Summary

OADP 1.7 ships a dual-mode ClusterServiceVersion (CSV): `OwnNamespace` and
`AllNamespaces` remain available in the same bundle. OwnNamespace behavior is
unchanged. AllNamespaces lets one operator instance reconcile the OADP custom
resources — `DataProtectionApplication` (DPA), `DataProtectionTest` (DPT), and
`CloudStorage` — in multiple tenant namespaces.

AllNamespaces is controlled by a cluster-admin-managed tenant namespace
allowlist. The allowlist decides which tenant CRs may reconcile and which
per-DPA workload identities and RBAC the operator creates. Whether and how
the manager cache gets scoped to the allowlist is a separate open decision
(§6.5).

This document explains why dual-mode is required, what changes for OADP, how
per-DPA workload identity and RBAC work, how the allowlist gates
reconciliation of the three tenant CRs, how the cache can be scoped to the
allowlist, and where the remaining gaps are.

This is not the OLMv1 transition plan, the migration runbook, or the
implementation status report. See [OLMv1 Transition Timeline](olmv1-transition-timeline.md),
[Install-Mode Wiring](../install-mode-wiring.md), and
[Upgrade Failure Analysis](../upgrade-failure-analysis.md) for those details.

## 2. Quick vocabulary

These nine terms are enough to start. The full glossary is in
[Appendix A](#appendix-a-glossary).

| Term | Meaning |
|---|---|
| **OLM-owned vs operator-owned** | OLM owns the CSV-created SAs and RBAC, in both install-namespace and cluster scope. OADP owns tenant-namespace SAs and CRBs. |
| **Install namespace / operator namespace** | Where the operator, CSV, and install-namespace SAs live. In OADP this is `openshift-adp`; the names are interchangeable in this document. |
| **Tenant namespace** | An allowlisted namespace, other than the install namespace, where tenant CRs and their workloads run. |
| **Tenant CR** | Any OADP custom resource subject to the allowlist: DPA, DPT, CloudStorage. All three share one admission class, one status contract, and one cache scope. |
| **DPA** | `DataProtectionApplication`; the OADP custom resource that requests workloads in a namespace. |
| **DPT** | `DataProtectionTest`; the one-shot backup/snapshot diagnostic CR. |
| **CloudStorage** | `CloudStorage`; the CR that requests a bucket (S3/GCS/Azure) be provisioned for object storage. |
| **Per-DPA workload / singleton operand** | A workload created for one DPA. A singleton operand may exist only once across the cluster. |
| **Allowlist** | Cluster-admin-controlled list of tenant namespaces. The operator namespace is implicit. |

## 3. Why dual-mode

### 3.1 Today: OwnNamespace

OADP is installed through OLM with `OwnNamespace`. OLM creates the CSV-declared
ServiceAccounts only in the operator's install namespace, and creates RBAC in
both install-namespace and cluster scope. The operator watches that namespace,
and each DPA deploys Velero, NodeAgent, and any optional operands into the same
namespace.

This model gives every customer one operator namespace. Running OADP for
several tenants means installing the operator several times, which OLMv1's
default cluster-scoped model does not support.

### 3.2 What AllNamespaces adds

`AllNamespaces` lets one OADP operator reconcile the same OADP custom
resources as 1.6 — DPA, DPT, and CloudStorage — in tenant namespaces, gated by
one allowlist.
Each DPA still deploys its own Velero and NodeAgent in its own namespace. That
is the multi-tenant model: one operator, one DPA per tenant namespace, and one
Velero per DPA.

The operator namespace remains the install namespace. It is not the same thing
as the set of namespaces the operator reconciles.

### 3.3 Why not AllNamespaces-only in 1.7

An AllNamespaces-only 1.7 CSV cannot upgrade a 1.6 OwnNamespace installation.
The existing namespaced OperatorGroup is incompatible with the new CSV's
install modes, so OLM fails the upgrade with `UnsupportedOperatorGroup` and
leaves the Subscription, InstallPlan, and CSV in a failed transition.

Dual-mode avoids that. A 1.6 customer upgrades to the 1.7 dual-mode CSV under
the existing OwnNamespace OperatorGroup, then switches the OperatorGroup to
global on 1.7. The eventual move to OLMv1 is a separate transition.

The failure analysis documents the tested upgrade paths and the remaining
recovery questions.

### 3.4 Version evolution

OADP 1.5 introduced NAC and had no VM File Restore. OADP 1.6 added VM File
Restore and expanded Velero/operator RBAC for VM and KubeVirt operations. OADP
1.7 adds dual-mode install, `OPERATOR_NAMESPACE`, the missing NAC
`permissions` entry, and the operator RBAC needed to manage per-DPA workload
ClusterRoles/CRBs. AllNamespaces does not add new permission rules; it changes
which RBAC objects OLM creates and binds.

## 4. Requirements and constraints

### 4.1 OLM creates workload identities only in the install namespace

OLM creates the CSV-declared ServiceAccounts only in the operator's install
namespace. It does not create tenant-namespace ServiceAccounts.

That is the central constraint behind this design:

- A tenant DPA's Velero and NodeAgent run in the tenant namespace.
- Velero, NodeAgent, and kubevirt-datamover use the `velero` ServiceAccount.
- Non-Admin Controller and VM File Restore use their own ServiceAccounts.
- Those ServiceAccounts and their cluster-scoped RBAC do not exist in tenant
  namespaces unless OADP creates them.

### 4.2 OLM creates RBAC in two scopes

OLM creates RBAC from two different CSV sections:

- `permissions` produces install-namespace Roles/RoleBindings.
- `clusterPermissions` produces cluster-scoped ClusterRoles/CRBs.

In AllNamespaces mode, OLM also lifts each `permissions` Role/RoleBinding to a
same-named ClusterRole/CRB, while leaving the install-namespace
Role/RoleBinding in place.

OLM does not create tenant-namespace SAs or RBAC.

| Object | OwnNamespace | AllNamespaces |
|---|---|---|
| CSV-declared SAs | install namespace | install namespace |
| `permissions` Roles/RoleBindings | install namespace | install namespace |
| `clusterPermissions` ClusterRoles/CRBs | yes | yes |
| `permissions` lifted ClusterRoles/CRBs | no | yes |
| CSV copies | no | every namespace |
| Tenant-namespace SAs/RBAC | no | no |

**OLM-created RBAC is not tenant RBAC.** Tenant identities and bindings are
OADP's responsibility.

### 4.3 OLMv1 constraints that shape this design

- OLMv1 operator-controller installs with its own cluster-admin
  ServiceAccount. `ClusterExtension.spec.serviceAccount` is deprecated and
  ignored.
- OLMv1 still validates the CSV's `installModes`; the bundle must declare
  AllNamespaces support.
- OLMv1 still renders CSV `permissions` and `clusterPermissions` and creates
  the CSV-declared ServiceAccounts in the install namespace.
- OLMv1 sets `olm.targetNamespaces` on the operator Deployment. In
  AllNamespaces this resolves to `""`, not unset.
- OLMv1 is cluster-scoped. The tenant allowlist and cache-scope problem remain.

The detailed component and RBAC model is in
[Install-Mode Wiring](../install-mode-wiring.md).

### 4.4 Scope

In scope:

- Dual-mode CSV.
- Operator namespace resolution.
- Per-DPA workload ServiceAccounts and RBAC.
- Tenant namespace allowlist for DPAs, DPTs, and CloudStorage CRs.
- Manager cache scoping.
- Cluster-wide singleton operand (kubevirt-datamover) and operator-namespace-only operands (NAC, VMFR).
- Upgrade path from 1.6 OwnNamespace to 1.7 AllNamespaces.
- Security and known gaps.

Out of scope:

- OLMv1 migration mechanics.
- Per-tenant PSA labeling, CLI/VMDP asset setup, or resource quotas.
- Automatic migration of existing OwnNamespace installations.
- Admission-time rejection of CRs outside the allowlist.

## 5. Entities and flow

```mermaid
flowchart LR
    subgraph OLM[Install]
        OG[OperatorGroup] --> CSV[CSV]
        CSV --> OP[OADP operator Deployment]
    end
    subgraph Tenant[Tenant namespace]
        DPA[DPA]
        Workloads[Velero and operands]
    end
    DPA --> OP
    OP --> GATE[tenant boundary layer]
    GATE --> CM[(oadp-tenant-namespace-allowlist)]
    GATE -->|allow| SA[velero SA and per-namespace CRB]
    SA --> Workloads
```

### 5.1 Entities

| Entity | Scope | Created by | Owned by | Purpose |
|---|---|---|---|---|
| OperatorGroup | Install namespace | Admin | OLM/user | Selects install mode |
| Subscription | Install namespace | Admin | OLM/user | Requests the CSV |
| InstallPlan | Install namespace | OLM | OLM | Resolves the CSV install |
| CSV | Install namespace | OLM | OLM | Declares install modes, SAs, RBAC, deployment |
| Operator Deployment | Install namespace | OLM | OLM | Runs the controller manager |
| Install-ns SAs | Install namespace | OLM | OLM/CSV | Operator and install-namespace workload identities |
| Install-ns Role/RoleBinding | Install namespace | OLM | OLM/CSV | Namespaced CSV permissions |
| ClusterRole/CRB | Cluster | OLM | OLM/CSV | Cluster-scoped CSV permissions |
| Tenant allowlist ConfigMap | Install namespace | Operator or admin | Unmanaged | Tenant namespace policy for DPA, DPT, CloudStorage |
| DPA | Tenant namespace | Tenant/admin | Unmanaged | Requests tenant workloads |
| DPT | Tenant namespace | Tenant/admin | Unmanaged | One-shot backup/snapshot diagnostic |
| CloudStorage | Tenant namespace | Tenant/admin | Unmanaged | Requests a bucket (S3/GCS/Azure) be provisioned |
| Stable workload ClusterRole | Cluster | Operator | Shared | Permission set for tenant workload SA |
| Tenant workload SA | Tenant namespace | Operator | DPA ownerRef | Identity for tenant workloads |
| Tenant CRB | Cluster | Operator | No ownerRef | Binds tenant SA to stable role |
| Allowlist ConfigMap | Install namespace | Operator or admin | Unmanaged | Which tenant namespaces may reconcile DPA, DPT, CloudStorage |
| Tenant workloads | Tenant namespace | Operator | DPA ownerRef | Velero, NodeAgent, kubevirt-datamover |
| Manager cache | Operator process | Operator | Process | Cluster-wide for tenant CRDs in 1.7; heavy types scoped to the allowlist is an open decision (§6.5) |

### 5.2 Lifecycle

| Object | Scope | Created by | Owned by | Created when | Deleted when |
|---|---|---|---|---|---|
| Install-ns SAs | Namespace | OLM | OLM/CSV | Install | CSV cleanup |
| Install-ns Roles/RoleBindings | Namespace | OLM | OLM/CSV | Install | CSV cleanup |
| Install-ns ClusterRoles/CRBs | Cluster | OLM | OLM/CSV | Install | CSV cleanup |
| Stable workload ClusterRole | Cluster | Operator | Shared | First DPA needing it | Never |
| Tenant workload SA | Namespace | Operator | DPA ownerRef | DPA reconcile | DPA deletion |
| Tenant CRB | Cluster | Operator | No ownerRef | DPA reconcile | Stale-binding cleanup |
| Allowlist ConfigMap | Namespace | Operator or admin | Unmanaged | Absent at reconcile (operator creates it empty) | Never; deleted ConfigMap is recreated empty |
| Workloads | Namespace | Operator | DPA ownerRef | DPA reconcile | Operand disable or DPA deletion |

### 5.3 Install namespace build-up

```mermaid
sequenceDiagram
    participant Admin
    participant OLM
    participant API as Kubernetes API
    participant Install as Install namespace
    participant Cluster as Cluster-scoped
    participant Operator

    Admin->>OLM: Install OADP Subscription
    Note over Install,Cluster: No OADP SAs or RBAC exist yet
    OLM->>API: Create CSV-declared ServiceAccounts
    API-->>Install: operator SA, velero SA, NAC SA, VMFR SA
    OLM->>API: Create install-namespace permissions
    API-->>Install: Roles + RoleBindings
    OLM->>API: Create cluster permissions
    API-->>Cluster: ClusterRoles + ClusterRoleBindings

    alt AllNamespaces
        OLM->>API: Lift permissions to cluster scope
        API-->>Cluster: Additional ClusterRoles + CRBs
        OLM->>API: Copy CSV to every namespace
        API-->>Install: CSV copies
    end

    OLM->>API: Create operator Deployment
    API-->>Install: operator Deployment
    Operator->>Operator: Start and acquire leader lease
    Note over Operator: Operator runs with the OLM-created operator SA
```

### 5.4 Tenant namespace build-up

```mermaid
sequenceDiagram
    participant Admin
    participant CM as Tenant allowlist ConfigMap
    participant Operator
    participant API as Kubernetes API
    participant Tenant as Tenant namespace
    participant Cluster as Cluster-scoped
    participant Workload

    Admin->>CM: Configure allowed tenant namespaces
    Note over Tenant,Cluster: Tenant namespace is empty
    Admin->>API: Create DPA in tenant namespace
    Operator->>CM: Read tenant allowlist
    Operator->>Operator: Check namespace

    alt Namespace not allowed
        Operator->>API: Set Reconciled=False, NamespaceNotAllowed
        Note over Tenant: No SA, RBAC, or workload is created
    else Namespace allowed
        Operator->>API: Create velero ServiceAccount
        API-->>Tenant: SA velero, ownerRef to DPA
        Operator->>API: Ensure stable ClusterRole oadp-velero
        API-->>Cluster: ClusterRole oadp-velero, shared by DPAs
        Operator->>API: Create CRB oadp-velero-tenant-a
        API-->>Cluster: CRB subject tenant-a/velero
        Operator->>API: Create Velero and NodeAgent
        API-->>Tenant: Deployment and DaemonSet
        Workload->>API: Pod uses SA velero
        API-->>Workload: Authorized through SA, CRB, and ClusterRole
    end

    Note over Operator: NAC and VMFR are operator-namespace-only, no tenant SA/ClusterRole/CRB is ever created for them
```

### 5.5 Flow summary

> OLM creates the install-namespace identities and RBAC; the operator creates
> tenant identities and bindings; the allowlist decides whether the tenant's
> DPA, DPT, and CloudStorage may reconcile; the DPA causes the workloads.

## 6. Design

### 6.1 Install modes

The CSV declares both modes:

```yaml
installModes:
- supported: true
  type: OwnNamespace
- supported: false
  type: SingleNamespace
- supported: false
  type: MultiNamespace
- supported: true
  type: AllNamespaces
```

The active mode is still selected by the OperatorGroup. Adding AllNamespaces
support does not change an existing namespaced installation.

### 6.2 Operator namespace resolution

Two environment variables, set by OLM in every install mode, answer different
questions:

- **`WATCH_NAMESPACE` — which install mode** (set from
  `olm.targetNamespaces`): a namespace name means `OwnNamespace`; `""` means
  `AllNamespaces`; unset means a configuration error. It is read only for
  install-mode detection and, as a fallback, by the STS credential flow.
  It must never be used to look up cluster objects.
- **`OPERATOR_NAMESPACE` — where the operator lives** (the pod's
  `metadata.namespace` via fieldRef): always the install namespace, never
  empty. Everything that needs the operator's own namespace uses this one —
  PSA labeling, CLI/VMDP setup, the tenant allowlist ConfigMap, STS
  credential creation.

Rule of thumb: `WATCH_NAMESPACE` picks the mode; `OPERATOR_NAMESPACE` locates
the pod.

OLM sets `WATCH_NAMESPACE` from `olm.targetNamespaces`:

- OwnNamespace: the operator's namespace.
- AllNamespaces: `""`, OLM's all-namespaces signal.

`OPERATOR_NAMESPACE` comes from the pod's `metadata.namespace` and is always
the install namespace. It is used for PSA labeling, CLI/VMDP setup, the
tenant allowlist ConfigMap, and STS credential creation. `WATCH_NAMESPACE`
is still set by OLM and selects the install mode; the STS credential flow
falls back to it only when `OPERATOR_NAMESPACE` is unset.

The startup helper distinguishes three states:

- `WATCH_NAMESPACE` set to a namespace: OwnNamespace.
- `WATCH_NAMESPACE` set to empty: AllNamespaces.
- `WATCH_NAMESPACE` unset: configuration error.

The empty-string fallback to `OPERATOR_NAMESPACE` is for the operator's own
namespace, not for determining the manager cache scope.

### 6.3 Per-DPA workload identity and RBAC

AllNamespaces requires OADP to create the workload ServiceAccounts and RBAC
that OLM would otherwise create in the install namespace.

#### Operator-namespace components

| Component | What it does | ServiceAccount | Scope |
|---|---|---|---|
| Operator | Reconciles DPAs and OADP resources | `openshift-adp-controller-manager` | One per OLM install; runs in install namespace |
| CLI/VMDP | Console download assets | `openshift-adp-controller-manager` | Install namespace only |

#### Per-DPA workloads

| Component | What it does | ServiceAccount | Per-DPA RBAC | Singleton operand |
|---|---|---|---|---|
| Velero | Backup and restore engine | `velero` | `oadp-velero` ClusterRole + per-namespace CRB | No |
| NodeAgent | File-level backup daemon | `velero` | Same as Velero | No |
| kubevirt-datamover | DataMover controller | `velero` | Same as Velero | Yes — FCFS |
| Non-Admin Controller | Non-admin backup API and controller | `non-admin-controller` | OLM-owned in the operator namespace; never created for tenants | Operator namespace only |
| VM File Restore | VM file restore controller | `oadp-vm-file-restore-controller-manager` | OLM-owned in the operator namespace; never created for tenants | Operator namespace only |

The operator itself is one per OLM install and is not a DPA operand. FCFS
applies only to kubevirt-datamover.

#### Ownership rule

The operator owns only the workload identity objects it creates in tenant
namespaces.

- **Install namespace:** OLM owns the CSV-declared ServiceAccounts, install-ns
  Roles/RoleBindings, and cluster-scoped ClusterRoles/CRBs.
- **Tenant namespaces:** OADP creates the ServiceAccount, owner-refs it to the
  DPA, and creates the per-namespace ClusterRoleBinding.
- Stable ClusterRoles are shared across DPAs and are not owned by any DPA.

This means the current velero behavior changes: OADP no longer owner-refs the
OLM-created `velero` ServiceAccount in the install namespace. It also does not
create an `oadp-velero-<install-namespace>` CRB; OLM's CSV binding already
covers the install namespace.

#### RBAC rules

The stable ClusterRole mirrors the CSV `clusterPermissions` for its
ServiceAccount:

- `oadp-velero` mirrors the `velero` cluster permissions, including
  `securitycontextconstraints use privileged`.

NAC and VMFR have no stable ClusterRole: the operator never creates them
outside the install namespace, and OLM owns them there. Their RBAC is the
CSV's `clusterPermissions` verbatim, so there is nothing to keep in sync.

The rules for `oadp-velero` are defined in Go and must be kept in sync with
`bundle/manifests/oadp-operator.clusterserviceversion.yaml`. That constraint
test already exists.

The operator's own RBAC stays scoped to the one stable role it creates. It
has `bind`, `patch`, and `update` on `clusterroles` scoped with
`resourceNames: [oadp-velero]`. `escalate` remains unscoped because the
create path carries no object name. The `bind` scope must stay limited to
`oadp-velero`. NAC and VMFR have no stable role to bind.

kubevirt-datamover deliberately has no separate ServiceAccount or workload
ClusterRole: its Deployment uses the `velero` ServiceAccount.

#### Creation and cleanup

```mermaid
sequenceDiagram
    participant DPA
    participant TenantDPA as Tenant DPA
    participant Operator
    participant RBAC
    participant Workload

    DPA->>Operator: Enable NAC or VMFR (operator namespace)
    Note over Operator: OLM-owned SA/RBAC already exist there, nothing to create
    Operator->>Workload: Create Deployment

    DPA->>Operator: Disable NAC or VMFR
    Operator->>Workload: Delete Deployment

    TenantDPA->>Operator: Enable NAC or VMFR
    Note over Operator: OperandNotAllowed, the operand is not reconciled

    DPA->>Operator: Delete DPA
    Operator->>RBAC: SA garbage-collected through ownerRef
    Operator->>RBAC: CRB cleanup is best-effort
```

Rules:

- Velero is always enabled. Its tenant ServiceAccount and CRB are created with
  the DPA.
- NAC and VMFR are reconciled only in the operator namespace. A tenant DPA
  that enables either operand is rejected at operand level (`OperandNotAllowed`);
  no tenant ServiceAccount, ClusterRole, or ClusterRoleBinding is ever created
  for them — not even when the flag is set. An operand Deployment left behind
  by an older build is deleted on the next reconcile.
- Disabling NAC or VMFR deletes the Deployment. A stale per-namespace CRB
  from an earlier build is deleted by the operand reconcile or by the
  stale-binding cleanup.
- A CRB deletion failure fails and requeues the reconcile.
- Deleting a DPA garbage-collects its tenant ServiceAccount through the owner
  reference. CRB cleanup is best-effort.
- Deleting the last DPA leaves its CRB behind. This is accepted for now and
  documented as a future cleanup item.

### 6.4 Tenant namespace allowlist

The allowlist is the control point for multi-tenant AllNamespaces. It decides
which tenant CRs — DPA, DPT, and CloudStorage — may reconcile, which tenant
workload identities may be created, and which namespaces the cache needs.

#### Behavior

- ConfigMap: `oadp-tenant-namespace-allowlist` in the operator namespace.
- Key: `namespaces`.
- Format: exact namespace names separated by commas, newlines, or whitespace.
- The operator namespace is implicitly allowed and is not controlled by the
  ConfigMap.
- OwnNamespace mode ignores the ConfigMap.
- The operator creates the ConfigMap with an empty `namespaces` key when it is
  absent. It never overwrites an existing ConfigMap.
- If the ConfigMap is deleted, the operator recreates the empty default. The
  operator namespace continues; all tenant namespaces stop reconciling.
- A missing or empty `namespaces` key means no tenant namespaces are allowed.
- Removing a namespace from the allowlist is a revocation, not just a
  pause: the per-namespace workload ClusterRoleBindings for that namespace
  (`oadp-velero-<ns>`, `oadp-non-admin-controller-<ns>`,
  `oadp-vm-file-restore-controller-manager-<ns>`) are deleted by the
  operator's stale-binding cleanup. The tenant loses cluster access for its
  own workloads until the namespace is allowed again.
- CR updates in a removed namespace are accepted by the API but are not
  reconciled until the namespace is allowed again.
- Workloads, ServiceAccounts, and the stable shared `oadp-velero` ClusterRole are
  not deleted. The tenant loses the ability to run backups and restores until
  the namespace is allowed again. Re-adding the namespace recreates the CRBs
  on the next reconcile.
- DPT and CloudStorage are gated by the same ConfigMap as DPAs, through one
  shared gate implementation. The gate is evaluated at the top of every
  reconciliation, before any spec validation, secret or BSL lookups, or
  network calls.
- All three controllers watch the ConfigMap and re-enqueue their own CRs when
  it changes. A CR that was denied becomes eligible as soon as its namespace
  is allowlisted, without waiting for an unrelated event; a CR that lost
  eligibility is re-evaluated to the denied status.
- A denied DPT is marked `Status.Phase = "Denied"` with the reason in
  `Status.ErrorMessage`. No backup location lookup, upload test, outbound
  connection, or VolumeSnapshot is performed.
- A denied CloudStorage is marked `BucketReady=False`, reason
  `NamespaceNotAllowed`. No credentials are read and no bucket is created.

All three denial stamps name the same reason, `NamespaceNotAllowed`:

| CRD | Denial stamp |
|---|---|
| DPA | `Reconciled=False`, reason `NamespaceNotAllowed` |
| DPT | `Status.Phase=Denied`, reason in `Status.ErrorMessage` |
| CloudStorage | `BucketReady=False`, reason `NamespaceNotAllowed` |

No tenant resources are created or modified for a denied DPA, DPT, or
CloudStorage CR.

```mermaid
sequenceDiagram
    participant Admin
    participant CM as tenant allowlist ConfigMap
    participant Tenant
    participant Operator
    participant DPA
    participant RBAC
    participant Workload

    Admin->>CM: Set allowed tenant namespaces
    Tenant->>DPA: Create DPA in tenant namespace
    Operator->>CM: Read allowlist
    Operator->>Operator: Check namespace

    alt Namespace allowed
        Operator->>RBAC: Create per-DPA SA and CRB
        Operator->>Workload: Reconcile Velero and operands
    else Namespace not allowed
        Operator->>DPA: Reconciled=False, NamespaceNotAllowed
        Note over Operator: No SA, RBAC, or workload is created
    end
```

DPT and CloudStorage take the same deny branch with their own status stamp
(`Status.Phase=Denied` and `BucketReady=False`, respectively). There is no
ambiguity about which gate applies: one implementation, one reason string.

The gate is reconcile-time only. There is no admission webhook or
ValidatingAdmissionPolicy in this design, so a DPA, DPT, or CloudStorage CR
can exist in a denied namespace and remain unreconciled. An admission webhook
reusing the same gate logic is the intended next enforcement point; it is
deferred, not rejected, and is specified in
[§6.8](#68-tenant-boundary-layer).

### 6.5 Cache scope

The manager cache watches the three tenant CRDs — DPA, DPT, and
CloudStorage — cluster-wide. They are few and small, so the denial path can
always see and stamp a denied CR (`NamespaceNotAllowed`), no matter which
namespaces the heavy-type cache is scoped to. The heavy types — Secrets,
ConfigMaps, Deployments, DaemonSets — watch cluster-wide in 1.7; that is new
behavior, and OwnNamespace installs keep the operator-namespace-scoped cache
they have today (`DefaultNamespaces: {operatorNamespace: {}}`). The
operator's memory limit is 512Mi. Secrets are the largest cache component by
a wide margin, so the intended end state is scoping Secrets — and then the
other heavy types — to the operator namespace plus the allowlist via
`cache.Options.ByObject`; the tenant CRDs stay cluster-wide because the
denial-status path reads them.

Whether and how the heavy-type cache is scoped is an open decision (below),
shared by all three controllers: DPA, DPT, and CloudStorage all read through
the one manager cache, so whatever scope is chosen must serve all three. An inconsistent per-controller scope is worse
than none — the cache either covers the same namespaces as the gate, or it
makes reads fail against un-cached namespaces (see the "unknown namespace
for the cache" behavior below).

Current controller-runtime has no runtime API for changing
`cache.Options.DefaultNamespaces`; the multi-namespace cache is static. Both
options below therefore need an explicit cache rebuild path.

#### Option A: startup-scoped cache with restart

- Read the allowlist before creating the manager.
- Set `DefaultNamespaces` to the operator namespace plus the allowed tenant
  namespaces.
- On allowlist changes, the operator reports `RestartRequired` and a rollout is
  required for additions.
- Removals stop reconciliation immediately through the gate; cached objects
  remain until the restart.
- Simpler and lower risk; one rollout per allowlist addition.

#### Option B: manager rebuild on allowlist change

- Keep the same startup-scoped cache.
- Watch the ConfigMap with an uncached client.
- On change, stop the manager, rebuild it with the new `DefaultNamespaces`,
  and restart the controllers.
- No pod restart, but all caches resync and reconciles pause briefly.
- More code and lifecycle complexity.

```mermaid
sequenceDiagram
    participant Operator
    participant CM as tenant allowlist ConfigMap
    participant Manager
    participant Cache

    Note over Operator: Option A - startup scope
    Operator->>CM: Read allowlist at startup
    Operator->>Manager: NewManager with DefaultNamespaces
    Manager->>Cache: Cache operator and allowed tenant namespaces
    Operator->>CM: Allowlist changed
    Operator->>Operator: RestartRequired / rollout

    Note over Operator: Option B - rebuild
    Operator->>CM: Watch allowlist
    Operator->>Manager: Stop current manager
    Operator->>Manager: Rebuild with new DefaultNamespaces
    Manager->>Cache: Resync scoped cache
```

Both options:

- Always cache the operator namespace.
- Enable `cache.TransformStripManagedFields`.
- Scale watch count with `allowed namespaces × watched GVKs`, not with total
  cluster namespaces.
- Need a memory and watch-count measurement before a final decision.

The cache option is intentionally left open. Memory impact and watch count are
listed in [Gaps and open questions](#10-gaps-and-open-questions).

### 6.6 Singleton and operator-namespace-only operands

Some per-DPA operands can only have one instance across the cluster, but
they no longer behave identically:

- Non-Admin Controller — operator namespace only
- VM File Restore — operator namespace only
- kubevirt-datamover — first-come-first-served (FCFS) across namespaces

NAC and VMFR are not shared across tenant trust boundaries: NAC watches
NonAdminBackups cluster-wide and routes them to the Velero in its own
namespace, so any tenant that claimed it would be able to read every
non-admin backup on the cluster and set the enforcement specs for all of
them. They are reconciled only in the operator namespace. kubevirt-datamover
is safe to keep as FCFS: it creates data-migration objects for its own DPA
and does not route other tenants' backups.

A tenant DPA that enables NAC or VMFR is **not** rejected as a whole. The
operand is not reconciled, the DPA reports the operand's condition with
reason `OperandNotAllowed`, and the rest of the DPA reconciles normally.

A tenant DPA that loses the FCFS check for kubevirt-datamover is likewise not
rejected as a whole. The operand is not reconciled, the DPA reports the
operand's condition with reason `SingletonAlreadyOwned` naming the owning
namespace and DPA, and the rest of the DPA reconciles normally.

No whole-DPA rejection exists for singleton or operand cases. Velero and
the DPA's other operands always reconcile.

The owner is re-evaluated on the next reconcile. If the owner is deleted, a
losing DPA can claim the singleton on its next reconcile.

```mermaid
sequenceDiagram
    participant DPA_A
    participant DPA_B
    participant Operator

    DPA_A->>Operator: Enable kubevirt-datamover
    Operator->>Operator: No existing datamover deployment
    Operator->>DPA_A: Reconcile succeeds

    DPA_B->>Operator: Enable kubevirt-datamover
    Operator->>Operator: Datamover already owned by DPA_A namespace
    Operator->>DPA_B: Operand disabled, KubevirtDatamoverReady=False, SingletonAlreadyOwned
    Note over DPA_B: DPA reconciles normally, the datamover operand is not reconciled

    DPA_A->>Operator: Delete DPA
    Note over DPA_B: On next reconcile, may claim kubevirt-datamover
```

The operand identity model is in §6.3: NAC and VMFR have no tenant RBAC at
all — their ServiceAccounts and ClusterRoles are OLM-owned in the operator
namespace, and tenant DPAs that enable them get the operand rejected with
`OperandNotAllowed`. kubevirt-datamover uses the velero ServiceAccount and is
covered by the velero RBAC wherever its DPA is reconciled.

**Migration note (1.6 → 1.7).** Tenant DPAs that enable NAC or VMFR no longer
have those operands reconciled after upgrade. On the next reconcile the
operator deletes any NAC/VMFR Deployment it finds in the tenant namespace
(the operand is rejected, like a disabled operand) and removes the stale
per-namespace CRB. Administrators should disable the NAC/VMFR flags in
tenant DPAs, or move NAC/VMFR enablement into the operator-namespace DPA,
where non-admin backups and file restores are expected to be managed.

### 6.7 What survives under OLMv1

| Change | OLMv1 status |
|---|---|
| Dual-mode CSV | Still valid; OLMv1 validates AllNamespaces support |
| `OPERATOR_NAMESPACE` | Works; `WATCH_NAMESPACE` resolves to `""` |
| CSV `permissions` / `clusterPermissions` | Still rendered; SAs created in install namespace |
| Per-DPA tenant RBAC | Still required; OLMv1 creates no tenant SAs or bindings |
| Allowlist | Still required; gates DPA, DPT, and CloudStorage; cluster scope makes it more important |
| Cache scope | Runtime behavior; still relevant |
| `deploy-olm-allnamespaces` | OLMv0 only; replaced by `ClusterExtension` |
| `escalate`/`bind` | CSV RBAC is still rendered; no admin-provided install SA |

### 6.8 Tenant boundary layer

The allowlist is enforced through one shared boundary component — a gate —
consumed by all three OADP controllers (DPA, DPT, CloudStorage). One decision
implementation, three consumers; there is no per-controller copy of the logic,
so the three cannot drift apart.

```mermaid
flowchart LR
    DPA[DataProtectionApplication] --> DPAK[DPA reconciler]
    DPT[DataProtectionTest] --> DPTK[DPT reconciler]
    CS[CloudStorage] --> CSK[CloudStorage reconciler]
    DPAK --> GATE[Tenant boundary layer]
    DPTK --> GATE
    CSK --> GATE
    GATE --> CM[(oadp-tenant-namespace-allowlist ConfigMap)]
    GATE -->|allow| OK[Reconcile resources]
    GATE -->|deny| NS[NamespaceNotAllowed: condition or phase, metric, event]
```

#### Decisions

- **Any code path that reads tenant CRs passes through the gate.**
  Status updaters, metrics, watch handlers, and future controllers act on a
  tenant CR only after the gate allows its namespace; predicate handlers
  only enqueue and re-evaluate. New controllers must be wired through the
  same path.
- **One gate, one contract.** A namespace is evaluated identically for every
  tenant CR. The gate is the only place that reads the allowlist.
- **Two enforcement points, same answer.** Reconcile-time checks (and, when
  added, an admission webhook reusing the same gate) return the same
  decision, so the reconciler never contradicts an admission decision.
- **Cohesion without coupling.** The three controllers do not know about each
  other. The boundary layer owns namespace policy parsing, the implicit
  operator namespace, default ConfigMap creation/recreation, and gate metrics.
  Status stamping stays per-controller under one shared contract and reason
  string (`NamespaceNotAllowed`). Controllers depend on the boundary's
  interface, not on each other and not on the concrete ConfigMap
  implementation — the source can change (ConfigMap → a future policy CRD)
  without touching them.
- **Shared status contract.** A denied DPA is `Reconciled=False` /
  `NamespaceNotAllowed`; a denied CloudStorage is `BucketReady=False` /
  `NamespaceNotAllowed`; a denied DPT is `Status.Phase=Denied` with the same
  reason in `ErrorMessage`. All carry the same reason string.
- **One metrics vocabulary.** Gate decisions are counted per controller
  (`oadp_tenant_gate_denied_total{controller=...}`), so operators can see
  denials without parsing logs.

```mermaid
flowchart TD
    REQ([Reconcile request]) --> NS{namespace}
    NS -->|operator namespace| ALLOW[Allow]
    NS -->|not operator namespace| MODE{install mode}
    MODE -->|OwnNamespace| DENY
    MODE -->|AllNamespaces| CM[(Read allowlist ConfigMap)]
    CM -->|namespaces key missing or empty| DENY[Deny]
    CM -->|namespace not listed| DENY
    CM -->|namespace listed| ALLOW
    DENY --> STAMP[Stamp denial, bump oadp_tenant_gate_denied_total, emit event]
    STAMP --> DONE[Return; CR not reconciled]
    ALLOW --> GO[Reconcile]
```

#### Consequences

- The boundary exposes its namespace list (`Namespaces()`) as the seam the
  cache decision in [§6.5](#65-cache-scope) should be built on. When a scoped
  cache is adopted, its scope must derive from the same source, so gate and
  cache cannot disagree about which namespaces exist as far as OADP is
  concerned.
- An admission webhook, if added, validates against the same gate and rejects
  denied CRs at the door; the reconciler check remains as the safety net.
- The per-controller wiring stays thin: a veto at the top of the reconcile
  function, a status stamp, an event.
- The boundary is not responsible for operand RBAC, singleton semantics
  (FCFS), or admission policy *authoring*; it is the runtime enforcement
  point only.

## 7. Security

### Tenant trust model: RBAC and role aggregation

#### Trust level
A namespace in which a DPA can be created must be
treated as `openshift-adp`-equivalent: a path to cluster-admin for
everyone who can create CRs there. Two reasons: creating a DPA makes the
operator reconcile a tenant `velero` ServiceAccount bound to the
near-cluster-admin, cluster-wide `oadp-velero` ClusterRole (including
`securitycontextconstraints use privileged`), and any pod in the
namespace can then run as that ServiceAccount. The allowlist decides
*which namespaces* hold this trust and nothing more; it is not a
mechanism for admitting untrusted users. An allowlisted tenant DPA
equals a cluster-admin-equivalent workload.

```mermaid
flowchart LR
    A[edit holder in allowlisted namespace] --> B[Create DPA]
    B --> C[Operator reconciles tenant velero SA]
    C --> D[SA bound to oadp-velero ClusterRole]
    D --> E[Run a pod as the velero SA]
    E --> F[Near-cluster-admin access]
```

#### OLMv0 role aggregation (CVE-2026-133354)
OLM generates a ClusterRole per API an operator provides and labels it
`aggregate-to-admin` / `aggregate-to-edit` / `aggregate-to-view`,
folding it into the built-in roles. Nothing in the OADP bundle opts out
of this, so every `edit` holder in an allowlisted namespace can
create/read DPA, DPT, and CloudStorage — and can build the path above.
This is the CVE-2026-133354 finding; treat it as the expected exposure,
not as an anomaly.

#### Explicit RBAC is the supported path
Least-privilege
tenant access means explicit, per-namespace binds of the editor/viewer
ClusterRoles that ship in `config/rbac/` — for example
`dataprotectionapplication_editor_role.yaml` / `_viewer_role.yaml` and
the CloudStorage/DPT equivalents. Cluster administrators who want
aggregation off cluster-wide under the CVE-2026-133354 mitigation
(`OLMConfig spec.features.roleAggregation: {disable: true, enableAPIs:
...}`) must not add OADP APIs to `enableAPIs`. That mitigation is
cluster-wide and affects every operator; it is the cluster admin's
lever, not OADP's. Under OLMv1, aggregation does not exist, and the
explicit binds are the only path — tenant documentation assumes them.

#### Image and spec overrides are ignored
Outside the
operator namespace, `spec.unsupportedOverrides` is not honored at all
(it exists to run arbitrary images as velero/node-agent); the DPA
reconciles with release images and the operator reports the ignored keys
on the `UnsupportedOverridesIgnored` condition (reason
`OperandNotAllowed`) plus an event. The operator namespace keeps
`unsupportedOverrides` as the deliberate escape hatch.

#### What stays true regardless
The allowlist gate runs before any
tenant-CR reconcile; operand rejection, DPT own-namespace PVC scoping,
and the revocation cleanup bound what a *trusted* tenant can break. None
of this makes a tenant namespace safe for untrusted users — it only
stops operations a tenant was never meant to have.

### CloudStorage credentials and ownership

The CloudStorage ownership gate applies to tenant-namespace CRs only; the
operator namespace adopts existing buckets without the tag check (operator
installs already point at pre-existing buckets and must not break on
upgrade).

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

- **Tenant CloudStorage CRs cannot use the operator's cloud identity.** In
  the operator namespace, the operator's STS/WIF identity is used for bucket
  operations. In tenant namespaces, the operator must use the tenant's own
  `creationSecret`. The operator never adopts a bucket it does not own —
  ownership is an OADP tag written at bucket creation — and it never marks
  ready or rewrites tags on unowned buckets. Outside the operator namespace,
  CloudStorage only provisions or touches buckets carrying that tag; the
  operator namespace keeps its existing behavior for admins pointing at
  existing buckets. A tenant cannot issue bucket operations with the
  cluster-owner's credentials.

### The tenant trust boundary in practice

- **The allowlist is the tenant trust boundary.** Allowlisting a namespace is
  equivalent to trusting everyone who can create CRs in it — under OLMv0
  role aggregation, every `edit` holder — with everything the operator will
  do on their behalf: DPA creation (with the near-admin velero ServiceAccount;
  tenant DPAs ignore `spec.unsupportedOverrides` entirely), DPT (outbound
  connections to object-storage endpoints, BSL credential reads, VolumeSnapshots
  targeting PVCs in the DPT's own namespace), and CloudStorage (bucket
  creation against the tenant's cloud account, using the tenant's own
  credentials).
- **Three CRs, one trust boundary.** Gating DPA alone re-opens exactly the
  hole the allowlist exists to close: CloudStorage provisions buckets and DPT
  makes outbound connections to storage endpoints. All three are gated by the
  same allowlist.
- **Default-deny NetworkPolicy is scoped to OADP-created pods.** The
  deny-by-default policy selects pods labeled `oadp.openshift.io/oadp-operator=True`,
  not every pod in the DPA namespace, so co-tenant workloads are not cut off.
- **Allowlist removal revokes cluster access.** The per-namespace workload
  ClusterRoleBindings for that namespace (velero, NAC, VMFR) are deleted by
  the operator's stale-binding cleanup. The tenant loses the ability to run
  backups and restores until the namespace is allowed again.
- **kubevirt-datamover is a trust decision.** Any allowlisted namespace may
  claim it first. NAC and VMFR are not decided by the allowlist — they are
  operator-namespace-only.

### RBAC ownership model

- **Install namespace versus tenant namespace.** OLM owns the install-namespace
  SAs and the RBAC it creates, including cluster-scoped RBAC. OADP creates and
  owns only the tenant-namespace workload identities.
- **The stable velero ClusterRole must stay in sync with the CSV.** The operator
  holds the ability to create and bind it through the documented `escalate`/`bind`
  model. Drift between the CSV and the Go rules would give tenant workloads
  the wrong permissions.
- **The `bind` scope stays on one role.** `bind`, `patch`, and
  `update` on `clusterroles` are scoped to `oadp-velero`, and no other role.
  NAC and VMFR have no stable role to bind.
- **No admission gate.** A denied DPA, DPT, or CloudStorage CR can exist as
  an object; the operator refuses to reconcile it but does not prevent its
  creation. (Admission-time rejection is deferred, not rejected; see
  [§6.8](#68-tenant-boundary-layer).)

## 8. Upgrade and migration

1. A 1.6 customer upgrades to the 1.7 dual-mode CSV under the existing
   OwnNamespace OperatorGroup. The upgrade succeeds.
2. The customer creates the tenant allowlist ConfigMap.
3. The customer swaps the OperatorGroup to global (`spec: {}`). OLM re-deploys
   the operator with `WATCH_NAMESPACE=""`.
4. Tenant CRs (DPA, DPT, CloudStorage) can now be created in allowlisted namespaces.
5. The eventual OLMv1 move happens after the 1.7 switch.

AllNamespaces-only is rejected for 1.7 because it prevents this seamless
upgrade. The [Upgrade Failure Analysis](../upgrade-failure-analysis.md) documents
the tested dual-mode path and the failed AllNamespaces-only path.

### Migrating multiple OADP installs

The main use case for AllNamespaces is customers running *several* OADP
installations today. The OperatorGroup swap alone does not migrate them;
OLM blocks overlapping OperatorGroups, and every namespaced install owns
the same CRDs. The multi-install path is:

1. Upgrade every install to 1.7 (dual-mode) under its existing OperatorGroup.
2. Remove the extra operator installs while keeping their DPAs and Velero
   (DPAs, Velero deployments, and Secrets are not owned by the operator
   install; they survive its removal).
3. Add each of those namespaces to the tenant allowlist.
4. Swap the surviving OperatorGroup to global.
5. Tenant DPAs re-reconcile under the surviving operator; Velero picks up
   where it left off.

```mermaid
flowchart LR
    A[1. Upgrade every install to 1.7 dual-mode] --> B[2. Remove extra installs, keep their DPAs and Velero]
    B --> C[3. Add each namespace to the allowlist]
    C --> D[4. Swap remaining OperatorGroup to global]
    D --> E[5. Tenants reconcile under the surviving operator]
```

Open points, stated honestly: between steps 2 and 5 the orphaned
workloads keep running but are not reconciled by any operator; only the
surviving operator-namespace DPA may hold NAC/VMFR, so non-admin
backups and VM file restores consolidate there (any tenant-side usage
is rejected with `OperandNotAllowed` until moved); CRBs of the removed
installs remain until stale-binding cleanup observes them.

A live test of this flow is required before 1.7, analogous to the
upgrade-failure analysis; it is not yet performed, and this section must
not be read as validated (see §10).

```mermaid
sequenceDiagram
    participant Admin
    participant OLM
    participant OADP16 as OADP 1.6 OwnNamespace
    participant OADP17 as OADP 1.7 dual-mode

    Admin->>OLM: Upgrade 1.6 to 1.7 dual-mode
    OLM->>OADP17: Install under existing OwnNamespace OperatorGroup
    Admin->>OLM: Swap OperatorGroup to global
    OLM->>OADP17: Re-deploy with WATCH_NAMESPACE=""
    Admin->>OADP17: Create tenant allowlist and tenant CRs (DPA, DPT, CloudStorage)
```

## 9. Assumptions

- OADP 1.7 ships the dual-mode CSV under OLMv0.
- OLM creates CSV-declared ServiceAccounts only in the install namespace.
- OLM creates RBAC in both install-namespace and cluster scope, and lifts
  `permissions` in AllNamespaces while leaving the originals.
- The operator namespace is implicitly allowed and cannot be removed from the
  tenant allowlist.
- The tenant allowlist gates reconciliation of DPA, DPT, and CloudStorage.
  The manager cache is cluster-wide in 1.7; scoping it to the allowlist is
  an open decision (§6.5).
- Enforcement is reconcile-time only; there is no admission webhook.
- There is one DPA per namespace.
- The `oadp-velero` ClusterRole is shared across DPAs; CRBs are per-namespace.
- NAC/VMFR never get tenant RBAC. The operand is rejected for tenants; any
  stale per-namespace CRB from an older build is deleted on reconcile or by
  the stale-binding cleanup.
- Last-DPA CRB cleanup is deferred.
- FCFS is re-evaluated on the next reconcile; a losing DPA's operand is skipped, not the DPA.
- Cache options A and B are both under consideration; no decision is made in
  this document.
- Per-tenant PSA labeling, CLI/VMDP setup, and resource quotas remain out of
  scope.

## 10. Gaps and open questions

### Open design questions

- **Cache option decision.** A scoped design watches the three tenant
  CRDs cluster-wide and scopes only the heavy types via
  `cache.Options.ByObject`. The 1.7 cache is cluster-wide; Option A vs
  Option B remains open and needs a measurement with the per-type shape
  in place.
- **Secrets cache scoping target.** The intended end state is scoping
  Secrets — and later the other heavy types — to the operator namespace
  plus the allowlist via `cache.Options.ByObject`, targeting well under
  the 512Mi limit. 1.7 ships cluster-wide; measurement on a large cluster
  is required before this is adopted.
- **Admission-time rejection.** Designed but deferred; the reconciler gate
  is the only enforcement in 1.7. An admission webhook reusing the same
  gate is the intended next enforcement point.
- **DPT denial has no `Conditions`.** Denial is stamped in `Status.Phase`
  and `ErrorMessage`; DPT has no conditions today — revisit in a future
  API revision. The error message contains the `NamespaceNotAllowed`
  reason. Snapshot tests that target a PVC in another namespace are
  refused.

### Accepted positions

- **Allowlist removal revokes the workload CRBs**, but existing
  workloads, ServiceAccounts, and other non-CRB state remain until the
  DPA is deleted.
- **NAC and VMFR are operator-namespace only** (see §6.6). A tenant DPA
  that enables them is not rejected; the operand is skipped with
  `OperandNotAllowed` and the rest of the DPA reconciles normally.
- **Last-DPA CRB leftover.** Cluster-scoped CRBs for velero, NAC, and
  VMFR are cleaned up for namespaces that no longer have a DPA **or
  that are no longer allowlisted**, whenever any DPA reconcile runs. The
  last DPA's CRBs in the operator namespace are always allowed; a future
  finalizer or cleanup pass is still required for the last-tenant-DPA
  case. Accepted for now.
- **FCFS is enforced per operand.** A losing kubevirt-datamover DPA gets
  its operand rejected with `SingletonAlreadyOwned` in the operand
  condition; the DPA reconciles its other workloads normally.
- **FCFS reclaim is not event-driven.** A losing DPA may not claim a
  freed singleton until it is next reconciled.
- **Denied CRs can exist.** There is no admission-time rejection. A DPA,
  DPT, or CloudStorage CR in a denied namespace remains unreconciled
  until the namespace is allowlisted or the CR is deleted.
- **STS credential flow** prefers `OPERATOR_NAMESPACE`; `WATCH_NAMESPACE` is
  used only as the fallback when `OPERATOR_NAMESPACE` is unset.

### Validation pending

- **CloudStorage STS flow.** The bucket client no longer reads the STS
  secret from the CR's namespace; the STS fallback is operator
  namespace-only, and tenant CRs must use their own `creationSecret`.
  Live verification of STS-provisioned buckets in both modes is pending.
- **Multi-install migration.** The documented path for customers with
  several OADP installs has open points on orphaned workloads and
  NAC/VMFR consolidation; it needs a live test like the upgrade-failure
  analysis before 1.7.
- **DPA/allowlist gate** is validated at reconcile time on a live
  cluster; admission-time rejection is unvalidated.
- **OLMv0 deprecation and OLMv1 default dates need a primary source.**
  The design should not assert exact dates without one.
- **OLMv1 target payload verification.** The OLMv1 behavior described
  here should be checked against the operator-controller version shipped
  in the target OCP release.
- **AllNamespaces-only recovery remains untested.** It is not a 1.7
  path, but the failure analysis still lists the failed-transition
  recovery as open.

## 11. References

- [Install-Mode Wiring](../install-mode-wiring.md)
- [OLMv1 Transition Timeline](olmv1-transition-timeline.md)
- [Upgrade Failure Analysis](../upgrade-failure-analysis.md)
- [Archived AllNamespaces install mode design](archived/allnamespaces-install-mode_design.md)
- [OLM OperatorGroup design](https://github.com/operator-framework/operator-lifecycle-manager/blob/master/doc/design/operatorgroups.md)
- [OLMv1 design decisions](https://operator-framework.github.io/operator-controller/project/olmv1_design_decisions/)
- [operator-controller registry+v1 renderers (release-5.2)](https://github.com/openshift/operator-framework-operator-controller/blob/release-5.2/internal/operator-controller/rukpak/render/registryv1/generators/generators.go)
- [operator-controller bundle provider (release-5.2)](https://github.com/openshift/operator-framework-operator-controller/blob/release-5.2/internal/operator-controller/applier/provider.go)
- [controller-runtime cache options](https://pkg.go.dev/sigs.k8s.io/controller-runtime/pkg/cache)
- [Announcing OLM v1](https://www.redhat.com/en/blog/announcing-olm-v1-next-generation-operator-lifecycle-management)

## Appendix A: Glossary

### OLM and installation

| Term | Meaning in this document |
|---|---|
| **OLM** | Operator Lifecycle Manager. In this document, OLMv0 unless OLMv1 is explicitly named. |
| **OLMv0** | The classic OLM model: `CatalogSource`, `OperatorGroup`, `Subscription`, `InstallPlan`, and `CSV`. |
| **OLMv1** | The cluster-scoped OLM model using `ClusterCatalog` and `ClusterExtension`. It has no user-selectable install mode, but still validates CSV `installModes` and renders CSV RBAC. |
| **Operator** | The OADP controller manager. One per OLM install, running in the install namespace. It is not a DPA operand and is not subject to FCFS. |
| **OperatorGroup** | The OLMv0 object that selects the install mode by choosing target namespaces. |
| **Subscription** | The OLMv0 install request that selects a package, channel, and starting CSV. |
| **InstallPlan** | The OLM-generated execution plan for a Subscription/CSV. |
| **CSV** | `ClusterServiceVersion`. Declares install modes, ServiceAccounts, RBAC, and the operator Deployment. |
| **Source CSV** | The CSV in the install namespace. This is the source of truth. |
| **Copied CSV** | An OLM-created copy of the source CSV in another namespace in AllNamespaces mode. Not a source of truth. |
| **Install mode** | The mode selected by the OperatorGroup: `OwnNamespace` or `AllNamespaces`. |

### Namespaces and tenancy

| Term | Meaning in this document |
|---|---|
| **Install namespace** | The namespace where OLM installs the operator, creates the CSV and CSV-declared SAs, and runs the operator Deployment. In OADP this is `openshift-adp`. |
| **Operator namespace** | Same as install namespace. Used when talking about where the operator itself lives. It is implicitly allowed and is not controlled by the tenant allowlist. |
| **Tenant namespace** | An allowlisted namespace, other than the install namespace, where tenant CRs and their workloads run. |
| **Tenant** | A namespace-scoped administrative boundary. A tenant admin can create resources in the tenant namespace; the allowlist decides whether OADP will reconcile them. |
| **Tenant admin** | An administrator of a tenant namespace. The allowlist is the cluster-admin’s decision to trust that admin with OADP CR creation. |
| **Cluster-admin** | The cluster-scoped administrator who manages the tenant allowlist. |
| **OwnNamespace** | OLMv0 install mode where the operator watches only the install namespace. |
| **AllNamespaces** | OLMv0 install mode where the operator is installed with a global OperatorGroup and reconciles across namespaces. |
| **Multi-namespace** | OLM’s AllNamespaces behavior: one operator watching multiple namespaces. This alone does not provide tenant isolation. |
| **Multi-tenant** | OADP’s model on top of multi-namespace: tenant DPA/DPT/CloudStorage CRs, tenant workloads, allowlist, and per-DPA identity. |

### OADP objects and workloads

| Term | Meaning in this document |
|---|---|
| **DPA** | `DataProtectionApplication`. The OADP custom resource that requests Velero and related workloads in a namespace. |
| **DPT** | `DataProtectionTest`. One-shot diagnostic CR that measures backup upload speed, bucket metadata, or snapshot behavior. |
| **CloudStorage** | `CloudStorage`. The CR that requests a bucket (S3/GCS/Azure) be provisioned for object storage. |
| **Workload** | A runtime component created for a DPA: Velero, NodeAgent, NAC, VMFR, or kubevirt-datamover. |
| **Operand** | An optional workload enabled by a DPA: NAC, VMFR, or kubevirt-datamover. Velero and NodeAgent are core workloads, not optional operands. |
| **Per-DPA workload** | A workload created in the DPA’s namespace for that DPA. |
| **Singleton operand** | An operand that may have at most one instance across the cluster: kubevirt-datamover. NAC and VMFR are operator-namespace-only and outside the singleton model. The operator is not a singleton operand. |
| **FCFS** | First-come-first-served. The first allowlisted DPA to create the kubevirt-datamover Deployment owns it. The loser's operand is rejected with `SingletonAlreadyOwned`; the DPA reconciles normally. |
| **OperandNotAllowed** | The condition reason a DPA reports when an operand is refused — because it is operator-namespace-only (NAC, VMFR) or because the namespace is not allowed by the allowlist. The DPA reconciles its other workloads normally. |

### Kubernetes RBAC

| Term | Meaning in this document |
|---|---|
| **ServiceAccount (SA)** | A Kubernetes identity used by a pod. |
| **Role / RoleBinding** | Namespace-scoped permission set and the binding that grants it to an identity. |
| **ClusterRole / ClusterRoleBinding (CRB)** | Cluster-scoped permission set and the binding that grants it to an identity. |
| **Stable ClusterRole** | An operator-managed, shared ClusterRole such as `oadp-velero`. It is not owned by any DPA. |
| **`permissions`** | CSV field for namespace-scoped permissions. OLM creates Roles/RoleBindings in the install namespace. |
| **`clusterPermissions`** | CSV field for cluster-scoped permissions. OLM creates ClusterRoles/CRBs. |
| **Lifted RBAC** | OLM’s AllNamespaces behavior of creating ClusterRoles/CRBs from CSV `permissions` while leaving the original install-namespace Roles/RoleBindings in place. |

### Ownership and lifecycle

| Term | Meaning in this document |
|---|---|
| **OLM-owned** | Created and managed by OLM from the CSV. The operator does not owner-ref or delete it. |
| **Operator-owned** | Created and managed by OADP, normally in a tenant namespace. The operator owner-refs tenant SAs to the DPA. |
| **OwnerRef** | Kubernetes owner reference used for garbage collection. Tenant SAs are owner-ref’d to the DPA; CRBs cannot be. |
| **Reconcile** | The operator’s act of reading a DPA and creating or updating its resources. |
| **Allowlist revocation** | Removing a namespace from the allowlist stops reconciliation and deletes the tenant's workload ClusterRoleBindings (revocation, not deletion of workloads/SAs). Workloads and ServiceAccounts remain until the DPA is deleted. |

### Policy and runtime

| Term | Meaning in this document |
|---|---|
| **Allowlist** | `oadp-tenant-namespace-allowlist`. The cluster-admin-controlled list of tenant namespaces OADP may reconcile DPA, DPT, and CloudStorage CRs in. The operator namespace is implicit. |
| **Cache scope** | The namespaces the manager cache watches. It may be cluster-wide or scoped to the allowlist depending on the chosen cache option. |
| **Manager cache** | The controller-runtime informer cache used by the operator. It is separate from the allowlist’s reconciliation gate. |
